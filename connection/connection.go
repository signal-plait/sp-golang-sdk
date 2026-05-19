package connection

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// Connection is the auth-aware HTTP transport used by every SDK service.
// Construct one with [New] and pass it to fileupload.New / wovenexport.New.
//
// Connection is safe for concurrent use by any number of goroutines.
type Connection interface {
	// Token returns a current, valid access token. Exchanges if the
	// cache is cold; refreshes if past the 80% TTL mark. Concurrent
	// callers share a single in-flight exchange.
	Token(ctx context.Context) (string, error)

	// Do executes req with the Bearer header attached.
	//
	//   - On 401: forces one token refresh and retries once. A second
	//     401 propagates as *APIError{Code: "invalid_token"}.
	//   - On 5xx, 429, or network errors: retries with exponential
	//     backoff + jitter according to the configured RetryConfig.
	//     429 responses honour the Retry-After header.
	//   - Non-retryable 4xx: returned as *APIError.
	//   - 2xx/3xx: returned unchanged.
	//
	// The request body, if any, must be replayable for retry to work:
	// either http.NewRequest set GetBody automatically (for in-memory
	// bodies), or the caller set it explicitly. Bodies that cannot be
	// rewound are sent at most once.
	Do(req *http.Request) (*http.Response, error)

	// Close releases internal resources. Currently a no-op; reserved
	// for a future background refresher goroutine.
	Close() error
}

// Config configures a new Connection. Only ClientID, ClientSecret, and
// AuthBase are required; the rest have defaults.
type Config struct {
	ClientID     string
	ClientSecret string
	AuthBase     string
	Scopes       []string
	HTTPClient   *http.Client
	Logger       *slog.Logger
	UserAgent    string
	Retry        RetryConfig
}

// New constructs a Connection from cfg. It does not perform any network
// I/O - the first token exchange happens lazily on the first call to
// Token or Do.
func New(cfg Config) (Connection, error) {
	if cfg.ClientID == "" {
		return nil, errors.New("signalplait/connection: ClientID is required")
	}
	if cfg.ClientSecret == "" {
		return nil, errors.New("signalplait/connection: ClientSecret is required")
	}
	if cfg.AuthBase == "" {
		return nil, errors.New("signalplait/connection: AuthBase is required")
	}
	cfg.AuthBase = strings.TrimRight(cfg.AuthBase, "/")
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "sp-golang-sdk/dev"
	}
	cfg.Retry = applyRetryDefaults(cfg.Retry)

	return &connection{
		cfg:    cfg,
		http:   cfg.HTTPClient,
		logger: cfg.Logger,
		rng:    rand.New(rand.NewSource(time.Now().UnixNano())),
	}, nil
}

type connection struct {
	cfg    Config
	http   *http.Client
	logger *slog.Logger

	mu     sync.RWMutex
	cached *cachedToken

	flight singleflight.Group
	rng    *rand.Rand
	rngMu  sync.Mutex
}

func (c *connection) Close() error { return nil }

// Token returns a fresh access token, exchanging or refreshing if
// necessary. Concurrent callers share a single in-flight exchange.
func (c *connection) Token(ctx context.Context) (string, error) {
	now := time.Now()
	c.mu.RLock()
	if c.cached.fresh(now) {
		tok := c.cached.jwt
		c.mu.RUnlock()
		return tok, nil
	}
	c.mu.RUnlock()

	v, err, _ := c.flight.Do("token", func() (interface{}, error) {
		c.mu.RLock()
		if c.cached.fresh(time.Now()) {
			tok := c.cached.jwt
			c.mu.RUnlock()
			return tok, nil
		}
		c.mu.RUnlock()

		entry, err := c.exchange(ctx)
		if err != nil {
			return "", err
		}
		c.mu.Lock()
		c.cached = entry
		c.mu.Unlock()
		c.logger.Debug("sp-sdk: token minted", "expires_at", entry.expiresAt, "refresh_at", entry.refreshAt)
		return entry.jwt, nil
	})
	if err != nil {
		return "", err
	}
	return v.(string), nil
}

// invalidate drops the cached token so the next Token call exchanges.
// Used after a 401 response.
func (c *connection) invalidate() {
	c.mu.Lock()
	c.cached = nil
	c.mu.Unlock()
}

// Do implements the resiliency-retry loop. Each iteration calls
// attemptWithAuthRetry, which internally handles a single 401 retry
// after a forced token refresh. The outer loop handles 5xx, 429, and
// network errors with backoff.
func (c *connection) Do(req *http.Request) (*http.Response, error) {
	canReplayBody := req.Body == nil || req.GetBody != nil

	var (
		resp *http.Response
		err  error
	)
	for attempt := 1; attempt <= c.cfg.Retry.MaxAttempts; attempt++ {
		if attempt > 1 {
			if !canReplayBody {
				break
			}
			if req.GetBody != nil {
				newBody, gErr := req.GetBody()
				if gErr != nil {
					return nil, fmt.Errorf("signalplait: rewind request body: %w", gErr)
				}
				req.Body = newBody
			}
			delay := c.nextBackoff(attempt-1, resp)
			c.logger.Debug("sp-sdk: retrying",
				"attempt", attempt, "backoff", delay,
				"prev_status", statusOf(resp), "prev_err", errString(err))
			if waitErr := waitWithContext(req.Context(), delay); waitErr != nil {
				return nil, waitErr
			}
		}
		if resp != nil {
			drainAndClose(resp)
			resp = nil
		}

		resp, err = c.attemptWithAuthRetry(req)
		if err != nil {
			if !canReplayBody || isContextErr(err) {
				return nil, err
			}
			continue
		}
		if !c.cfg.Retry.isRetryable(resp.StatusCode) {
			return resp, nil
		}
	}

	if err != nil {
		return nil, err
	}
	return resp, nil
}

// attemptWithAuthRetry sends the request with a token. On 401 it
// invalidates the cached token, exchanges once, and retries the
// request a single time. The 401 retry is independent of the outer
// resiliency-retry budget.
func (c *connection) attemptWithAuthRetry(req *http.Request) (*http.Response, error) {
	tok, err := c.Token(req.Context())
	if err != nil {
		return nil, err
	}
	c.setAuthHeaders(req, tok)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}

	drainAndClose(resp)
	c.invalidate()

	if req.Body != nil && req.GetBody == nil {
		return nil, &APIError{
			StatusCode:  http.StatusUnauthorized,
			Code:        ErrInvalidToken.Error(),
			Description: "token refresh did not unblock the request; body is not replayable",
		}
	}
	if req.GetBody != nil {
		newBody, gErr := req.GetBody()
		if gErr != nil {
			return nil, fmt.Errorf("signalplait: rewind body after 401: %w", gErr)
		}
		req.Body = newBody
	}

	tok2, err := c.Token(req.Context())
	if err != nil {
		return nil, err
	}
	c.setAuthHeaders(req, tok2)
	return c.http.Do(req)
}

func (c *connection) setAuthHeaders(req *http.Request, tok string) {
	req.Header.Set("Authorization", "Bearer "+tok)
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", c.cfg.UserAgent)
	}
}

func (c *connection) nextBackoff(attempt int, lastResp *http.Response) time.Duration {
	c.rngMu.Lock()
	defer c.rngMu.Unlock()
	return c.cfg.Retry.backoffDelay(attempt, lastResp, c.rng)
}

func drainAndClose(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	_ = resp.Body.Close()
}

func waitWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func statusOf(resp *http.Response) int {
	if resp == nil {
		return 0
	}
	return resp.StatusCode
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func isContextErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

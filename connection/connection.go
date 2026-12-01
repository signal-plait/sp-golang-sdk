package connection

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net"
	"net/http"
	"net/url"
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
	// The token is attached to any https (or loopback) URL the request
	// names, so never pass Do a URL that came from a server response (a
	// "downloadUrl", a redirect target you resolved yourself): build the
	// URL from the API base. Do refuses a plain-http, non-loopback URL.
	//
	//   - On 401: drops the token it used (and only that one) and retries
	//     once with a fresh token. A second 401 is returned like any other
	//     response; the services turn it into *APIError{Code: "invalid_token"}.
	//   - On 5xx, 429, or network errors: retries with exponential
	//     backoff + jitter according to the configured RetryConfig.
	//     A Retry-After header (seconds or an HTTP date) sets the wait; one
	//     longer than RetryConfig.MaxRetryAfter ends the retrying, and the
	//     response is returned so the caller sees the wait asked for.
	//   - Any other response, 2xx to 4xx, is returned unchanged for the
	//     caller to read; Do itself returns an error only when the request
	//     could not be sent, a token could not be had, or retries ran out
	//     on a network error. The services parse a failed response into an
	//     *APIError.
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

// String and GoString redact the secret, so a Config printed with %v, %+v or
// %#v never carries it.
func (c Config) String() string {
	secret := ""
	if c.ClientSecret != "" {
		secret = "[redacted]"
	}
	return fmt.Sprintf("connection.Config{ClientID:%q ClientSecret:%q AuthBase:%q}", c.ClientID, secret, c.AuthBase)
}

// GoString is String, for %#v.
func (c Config) GoString() string { return c.String() }

// LogValue redacts the secret for slog, which would otherwise print the struct.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(slog.String("ClientID", c.ClientID), slog.String("ClientSecret", redacted(c.ClientSecret)), slog.String("AuthBase", c.AuthBase))
}

// MarshalJSON redacts the secret, so a Config encoded to JSON carries none. It
// also leaves out the scopes, retry policy, HTTP client, logger and user agent:
// the JSON is for a log line, and cannot be read back as a working Config.
func (c Config) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct{ ClientID, ClientSecret, AuthBase string }{c.ClientID, redacted(c.ClientSecret), c.AuthBase})
}

func redacted(secret string) string {
	if secret == "" {
		return ""
	}
	return "[redacted]"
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
	if err := ValidateBaseURL("AuthBase", cfg.AuthBase); err != nil {
		return nil, err
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = newDefaultHTTPClient()
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "sp-golang-sdk/dev"
	}
	cfg.Retry = applyRetryDefaults(cfg.Retry)

	// Copies, so the caller's client is not changed; their own CheckRedirect,
	// when set, is kept for API calls.
	apiClient := *cfg.HTTPClient
	callerCheck := apiClient.CheckRedirect
	apiClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		// Ours first: a caller's policy cannot switch the clear-text guard off.
		if err := refuseClearTextRedirect(req, via); err != nil {
			return err
		}
		if callerCheck != nil {
			return callerCheck(req, via)
		}
		return nil
	}
	tokenClient := *cfg.HTTPClient
	tokenClient.CheckRedirect = noRedirect

	return &connection{
		cfg:             cfg,
		http:            &apiClient,
		tokenHTTP:       &tokenClient,
		exchangeTimeout: tokenExchangeTimeout,
		logger:          cfg.Logger,
		rng:             rand.New(rand.NewSource(time.Now().UnixNano())),
	}, nil
}

// Default transport bounds. The default client sets no overall Timeout, because
// http.Client.Timeout also covers reading the response body: it would cut a
// large woven export or a slow upload off partway. Each phase that can stall
// has its own bound instead, and the caller's context bounds the whole call.
const (
	dialTimeout           = 10 * time.Second
	tlsHandshakeTimeout   = 10 * time.Second
	responseHeaderTimeout = 5 * time.Minute
)

// tokenFlightTimeout bounds a whole shared token exchange, retries included.
const tokenFlightTimeout = 3 * time.Minute

// tokenExchangeTimeout bounds one token exchange attempt. A var so a test can shorten it.
var tokenExchangeTimeout = 30 * time.Second

// newDefaultHTTPClient builds the client used when Config.HTTPClient is nil.
func newDefaultHTTPClient() *http.Client {
	var transport *http.Transport
	if shared, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = shared.Clone()
	} else {
		// The host program replaced http.DefaultTransport (tracing, a test
		// double): start from the stock settings instead.
		transport = &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, MaxIdleConns: 100, IdleConnTimeout: 90 * time.Second}
	}
	transport.DialContext = (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = tlsHandshakeTimeout
	transport.ResponseHeaderTimeout = responseHeaderTimeout
	return &http.Client{Transport: transport}
}

// refuseClearTextRedirect stops a redirect from carrying the bearer token (or,
// for a 307/308, the token request's secret) to a plain-http, non-loopback URL.
// Go already drops Authorization on a redirect to another host.
//
// Two more redirects are not followed at all, the 3xx coming back as the
// answer: any redirect of a request that is not a GET (a 307/308 would replay
// the upload body to the target, a 301/302/303 would turn it into a GET whose
// answer could be mistaken for the upload's), and any redirect of a request
// marked WithSafeRetriesOnly (the first hop was delivered).
func refuseClearTextRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return &redirectRefusedError{errors.New("signalplait: stopped after 10 redirects")}
	}
	if err := checkSecureURL("redirect target", req.URL); err != nil {
		return &redirectRefusedError{err}
	}
	// A loopback http target is a local test server's own redirect, never a
	// way down from an https origin.
	if len(via) > 0 && via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return &redirectRefusedError{errors.New("signalplait: refusing a redirect from https to http")}
	}
	if len(via) > 0 && (via[0].Method != http.MethodGet || safeRetriesOnly(req.Context())) {
		return http.ErrUseLastResponse
	}
	return nil
}

// redirectRefusedError is a redirect the guard would not follow. It is final:
// sending the request again meets the same redirect.
type redirectRefusedError struct{ err error }

func (e *redirectRefusedError) Error() string { return e.err.Error() }
func (e *redirectRefusedError) Unwrap() error { return e.err }

// finalTransportError reports a transport failure that sending again cannot
// cure: a refused redirect, a certificate that does not verify.
func finalTransportError(err error) bool {
	var refused *redirectRefusedError
	var verify *tls.CertificateVerificationError
	return errors.As(err, &refused) || errors.As(err, &verify)
}

// noRedirect answers the token endpoint's 3xx as the answer it is: the endpoint
// never redirects, so a redirect is refused rather than replayed with the secret.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// ValidateBaseURL rejects a base URL that would send the client secret or a
// bearer token in clear text: it must be https, or http to a loopback address
// (a local test server), and carry no credentials, query or fragment. name is
// the Config field, for the message.
func ValidateBaseURL(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("signalplait: %s is not a valid URL", name)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("signalplait: %s must not carry credentials, a query or a fragment", name)
	}
	return checkSecureURL(name, u)
}

// checkSecureURL is the scheme and host half of ValidateBaseURL, for URLs that
// may carry a query (every request does).
func checkSecureURL(name string, u *url.URL) error {
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		if host == "localhost" {
			return nil
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("signalplait: %s %q must be an https URL (http is accepted only for localhost)", name, u.Redacted())
}

// tokenExchangeError marks an error that ended the request before it was sent
// (a token that could not be had, a URL that must not receive one): Do returns
// it as is rather than retrying.
type tokenExchangeError struct{ err error }

func (e *tokenExchangeError) Error() string { return e.err.Error() }
func (e *tokenExchangeError) Unwrap() error { return e.err }

type connection struct {
	cfg       Config
	http      *http.Client // API calls
	tokenHTTP *http.Client // the token endpoint: never followed through a redirect
	// exchangeTimeout bounds one token exchange attempt; read once at New, so a
	// flight outliving its caller never reads a variable a test has since reset.
	exchangeTimeout time.Duration
	logger          *slog.Logger

	mu     sync.RWMutex
	cached *cachedToken

	flight singleflight.Group
	rng    *rand.Rand
	rngMu  sync.Mutex
}

func (c *connection) Close() error { return nil }

// String, GoString and LogValue print nothing of the configuration: the
// connection holds the client secret and a cached bearer token, and a
// Connection printed with %v, %+v or %#v, or passed to slog, must show neither.
func (c *connection) String() string { return "signalplait.Connection{[redacted]}" }

// GoString is String, for %#v.
func (c *connection) GoString() string { return c.String() }

// LogValue is String, for slog.
func (c *connection) LogValue() slog.Value { return slog.StringValue(c.String()) }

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

	// The exchange runs detached from any one caller's context (values kept,
	// cancellation dropped) under its own bound, and each caller waits on its
	// own context: one caller giving up must not fail the callers sharing the
	// flight.
	ch := c.flight.DoChan("token", func() (interface{}, error) {
		flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenFlightTimeout)
		defer cancel()
		c.mu.RLock()
		if c.cached.fresh(time.Now()) {
			tok := c.cached.jwt
			c.mu.RUnlock()
			return tok, nil
		}
		c.mu.RUnlock()

		entry, err := c.exchange(flightCtx)
		if err != nil {
			return "", err
		}
		c.mu.Lock()
		c.cached = entry
		c.mu.Unlock()
		c.logger.Debug("sp-sdk: token minted", "expires_at", entry.expiresAt, "refresh_at", entry.refreshAt)
		return entry.jwt, nil
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		return res.Val.(string), nil
	}
}

// invalidate drops the cached token so the next Token call exchanges, but only
// when the cache still holds tok, the token the failed request used. A request
// that fails with a token another goroutine has already replaced must not throw
// the replacement away, or concurrent 401s each mint a new token.
func (c *connection) invalidate(tok string) {
	c.mu.Lock()
	if c.cached != nil && c.cached.jwt == tok {
		c.cached = nil
	}
	c.mu.Unlock()
}

// Do implements the resiliency-retry loop. Each iteration calls
// attemptWithAuthRetry, which internally handles a single 401 retry
// after a forced token refresh. The outer loop handles 5xx, 429, and
// network errors with backoff.
func (c *connection) Do(req *http.Request) (*http.Response, error) {
	canReplayBody := req.Body == nil || req.GetBody != nil
	safeOnly := safeRetriesOnly(req.Context())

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
					drainAndClose(resp)
					return nil, fmt.Errorf("signalplait: rewind request body: %w", gErr)
				}
				req.Body = newBody
			}
			delay := c.nextBackoff(attempt-1, resp)
			c.logger.Debug("sp-sdk: retrying",
				"attempt", attempt, "backoff", delay,
				"prev_status", statusOf(resp), "prev_err", errString(err))
			if waitErr := waitWithContext(req.Context(), delay); waitErr != nil {
				drainAndClose(resp)
				return nil, waitErr
			}
		}
		if resp != nil {
			drainAndClose(resp)
			resp = nil
		}

		resp, err = c.attemptWithAuthRetry(req)
		if err != nil {
			// A failed token exchange has already used its own retry budget
			// (exchange), so retrying the request here would multiply the two
			// and would retry a refused credential.
			var tokenErr *tokenExchangeError
			if errors.As(err, &tokenErr) {
				return nil, tokenErr.err
			}
			if !canReplayBody || isContextErr(err) || finalTransportError(err) || (safeOnly && !neverReachedServer(err)) {
				return nil, err
			}
			continue
		}
		if !c.cfg.Retry.isRetryable(resp.StatusCode) || c.cfg.Retry.waitTooLong(resp) {
			return resp, nil
		}
		if safeOnly && resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusServiceUnavailable {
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
	// The bearer token goes only to https (or loopback) URLs, whichever way
	// the service was built.
	if err := checkSecureURL("request URL", req.URL); err != nil {
		return nil, &tokenExchangeError{err: err}
	}
	tok, err := c.Token(req.Context())
	if err != nil {
		return nil, &tokenExchangeError{err: err}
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
	c.invalidate(tok)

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
		return nil, &tokenExchangeError{err: err}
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

func (c *connection) scheduledBackoff(attempt int) time.Duration {
	c.rngMu.Lock()
	defer c.rngMu.Unlock()
	return c.cfg.Retry.scheduledDelay(attempt, c.rng)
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

type safeRetriesKey struct{}

// WithSafeRetriesOnly marks a request, through its context, as one the server
// acts on and must not see twice (a woven export that saves a version). Do then
// retries it only when the server cannot have acted: a connection that was
// never made, a 429, or a 503. A 500, a 502, a 504 or a network error after the
// request went out is returned, not retried, because the work may be done.
func WithSafeRetriesOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, safeRetriesKey{}, true)
}

func safeRetriesOnly(ctx context.Context) bool {
	v, _ := ctx.Value(safeRetriesKey{}).(bool)
	return v
}

// neverReachedServer reports whether a transport error happened before any
// request bytes could have been sent: a failed dial or name lookup.
func neverReachedServer(err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr)
}

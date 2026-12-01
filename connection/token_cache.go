package connection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// cachedToken holds the current access token plus the two clocks the
// cache needs: expiresAt (when the server stops accepting it) and
// refreshAt (when we proactively mint a new one, conventionally at 80%
// of TTL).
type cachedToken struct {
	jwt       string
	expiresAt time.Time
	refreshAt time.Time
}

// fresh reports whether the token can be used right now without a
// refresh. A token between refreshAt and expiresAt is technically still
// valid but we prefer to mint a fresh one to keep idle integrations
// cache-warm.
func (t *cachedToken) fresh(now time.Time) bool {
	return t != nil && now.Before(t.refreshAt)
}

// maxTokenTTLSeconds bounds a token's lifetime as the SDK reads it, so a hostile
// or broken expires_in cannot overflow the clock arithmetic.
const maxTokenTTLSeconds = 24 * 60 * 60

// tokenResponse mirrors the OAuth 2.1 token endpoint response shape.
type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
	Scope       string `json:"scope"`
}

// exchange runs a client_credentials grant against the auth endpoint,
// retrying a network error, a 429 or a 5xx under the configured RetryConfig
// (the token endpoint answers 503 temporarily_unavailable when it cannot read
// the client's subscription, and 429 past 60 mints a minute). Any other answer,
// a refused credential among them, is final. Returns a populated cachedToken on
// success or an *APIError for any non-200 response.
func (c *connection) exchange(ctx context.Context) (*cachedToken, error) {
	var lastErr error
	for attempt := 1; attempt <= c.cfg.Retry.MaxAttempts; attempt++ {
		if attempt > 1 {
			delay := c.scheduledBackoff(attempt - 1)
			var apiErr *APIError
			if errors.As(lastErr, &apiErr) && apiErr.RetryAfter > delay {
				delay = apiErr.RetryAfter
			}
			c.logger.Debug("sp-sdk: retrying token exchange", "attempt", attempt, "backoff", delay, "prev_err", errString(lastErr))
			if err := waitWithContext(ctx, delay); err != nil {
				return nil, err
			}
		}
		tok, err := c.exchangeOnce(ctx)
		if err == nil {
			return tok, nil
		}
		// The caller's own context ending is final; the per-attempt timeout
		// ending is a stalled endpoint, which is worth another try.
		if ctx.Err() != nil || !c.exchangeRetryable(err) {
			return nil, err
		}
		lastErr = err
	}
	return nil, lastErr
}

// exchangeRetryable reports whether a failed exchange is worth another try.
func (c *connection) exchangeRetryable(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return c.cfg.Retry.isRetryable(apiErr.StatusCode) && apiErr.RetryAfter <= c.cfg.Retry.MaxRetryAfter
	}
	// A transport error (refused connection, reset, timeout): the request may
	// never have reached the server.
	var opErr *net.OpError
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &opErr) || (errors.As(err, &netErr) && netErr.Timeout()) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func (c *connection) exchangeOnce(ctx context.Context) (*cachedToken, error) {
	ctx, cancel := context.WithTimeout(ctx, c.exchangeTimeout)
	defer cancel()

	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	if len(c.cfg.Scopes) > 0 {
		form.Set("scope", strings.Join(c.cfg.Scopes, " "))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.cfg.AuthBase+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("signalplait: build token request: %w", err)
	}
	req.SetBasicAuth(c.cfg.ClientID, c.cfg.ClientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.cfg.UserAgent)

	resp, err := c.tokenHTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("signalplait: token exchange: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, ParseAPIError(resp)
	}
	defer resp.Body.Close()

	var body tokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxErrorBodyBytes)).Decode(&body); err != nil {
		return nil, fmt.Errorf("signalplait: decode token response: %w", err)
	}
	if body.AccessToken == "" || body.ExpiresIn <= 0 {
		return nil, fmt.Errorf("signalplait: token response missing access_token or expires_in")
	}

	if body.TokenType != "" && !strings.EqualFold(body.TokenType, "bearer") {
		return nil, fmt.Errorf("signalplait: token response has unsupported token_type %q", body.TokenType)
	}
	expiresIn := body.ExpiresIn
	if expiresIn > maxTokenTTLSeconds {
		expiresIn = maxTokenTTLSeconds
	}
	ttl := time.Duration(expiresIn) * time.Second
	now := time.Now()
	return &cachedToken{
		jwt:       body.AccessToken,
		expiresAt: now.Add(ttl),
		refreshAt: now.Add(ttl * 8 / 10),
	}, nil
}

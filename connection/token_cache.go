package connection

import (
	"context"
	"encoding/json"
	"fmt"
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

// tokenResponse mirrors the OAuth 2.1 token endpoint response shape.
type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
	Scope       string `json:"scope"`
}

// exchange runs a client_credentials grant against the auth endpoint.
// Returns a populated cachedToken on success or an *APIError for any
// non-200 response.
func (c *connection) exchange(ctx context.Context) (*cachedToken, error) {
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

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("signalplait: token exchange: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, ParseAPIError(resp)
	}
	defer resp.Body.Close()

	var body tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("signalplait: decode token response: %w", err)
	}
	if body.AccessToken == "" || body.ExpiresIn <= 0 {
		return nil, fmt.Errorf("signalplait: token response missing access_token or expires_in")
	}

	ttl := time.Duration(body.ExpiresIn) * time.Second
	now := time.Now()
	return &cachedToken{
		jwt:       body.AccessToken,
		expiresAt: now.Add(ttl),
		refreshAt: now.Add(ttl * 8 / 10),
	}, nil
}

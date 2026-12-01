package connection_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/signal-plait/sp-golang-sdk/connection"
)

func fastRetry(maxAttempts int) connection.RetryConfig {
	return connection.RetryConfig{
		MaxAttempts:    maxAttempts,
		InitialBackoff: 5 * time.Millisecond,
		MaxBackoff:     20 * time.Millisecond,
	}
}

// tokenEndpoint serves /oauth/token with the scripted handler and returns a
// connection pointed at it.
func tokenEndpoint(t *testing.T, retry connection.RetryConfig, handler http.HandlerFunc) connection.Connection {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	conn, err := connection.New(connection.Config{
		ClientID: "spc_test", ClientSecret: "sp_secret_test", AuthBase: srv.URL, Retry: retry,
	})
	if err != nil {
		t.Fatalf("connection.New: %v", err)
	}
	return conn
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprint(w, body)
}

func TestDo_ARetryAfterBeyondTheCapIsReturnedNotSlept(t *testing.T) {
	var hits int32
	conn, srv := newConnRetry(t, &tokenServer{ttl: 60}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Retry-After", "3600")
		writeJSON(w, 503, `{"error":"The service is restarting.","code":"service_restarting"}`)
	}), connection.RetryConfig{MaxAttempts: 3, InitialBackoff: 5 * time.Millisecond, MaxRetryAfter: 2 * time.Second})

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/x", nil)
	start := time.Now()
	resp, err := conn.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 503 {
		t.Errorf("status = %d, want the 503 handed back", resp.StatusCode)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("server hits = %d, want 1: a wait of an hour is not retried", got)
	}
	if time.Since(start) > time.Second {
		t.Errorf("Do took %s; it must not sleep through the Retry-After", time.Since(start))
	}
	if got := connection.ParseAPIError(resp).RetryAfter; got != time.Hour {
		t.Errorf("the caller should read the wait asked for, got %s", got)
	}
}

func TestDo_ARetryAfterWithinTheCapIsHonouredAsAnHTTPDate(t *testing.T) {
	var hits int32
	conn, srv := newConnRetry(t, &tokenServer{ttl: 60}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			w.Header().Set("Retry-After", time.Now().Add(1500*time.Millisecond).UTC().Format(http.TimeFormat))
			writeJSON(w, 429, `{"error":"slow down"}`)
			return
		}
		w.WriteHeader(200)
	}), fastRetry(3))

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/x", nil)
	start := time.Now()
	resp, err := conn.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("status = %d, want 200 after the wait", resp.StatusCode)
	}
	// HTTP dates have one-second resolution, so a 1.5 s wait can read as 0.5 s.
	if time.Since(start) < 400*time.Millisecond {
		t.Errorf("waited %s; the date form of Retry-After was ignored", time.Since(start))
	}
}

func TestToken_RetriesATemporaryUnavailableMintThenSucceeds(t *testing.T) {
	var hits int32
	conn := tokenEndpoint(t, fastRetry(3), func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) < 3 {
			writeJSON(w, 503, `{"error":"temporarily_unavailable","error_description":"The token could not be issued right now; try again shortly."}`)
			return
		}
		writeJSON(w, 200, `{"access_token":"jwt","token_type":"Bearer","expires_in":60}`)
	})

	tok, err := conn.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if tok != "jwt" || atomic.LoadInt32(&hits) != 3 {
		t.Errorf("token %q after %d hits, want jwt after 3", tok, hits)
	}
}

func TestToken_ReturnsTheLastTemporaryUnavailableWhenTheBudgetRunsOut(t *testing.T) {
	var hits int32
	conn := tokenEndpoint(t, fastRetry(2), func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		writeJSON(w, 503, `{"error":"temporarily_unavailable"}`)
	})

	_, err := conn.Token(context.Background())
	if !errors.Is(err, connection.ErrTemporarilyUnavailable) {
		t.Fatalf("err = %v, want ErrTemporarilyUnavailable", err)
	}
	if atomic.LoadInt32(&hits) != 2 {
		t.Errorf("hits = %d, want the 2 attempts allowed", hits)
	}
}

func TestToken_AMintBudgetRefusalWithALongRetryAfterIsNotSlept(t *testing.T) {
	var hits int32
	conn := tokenEndpoint(t, fastRetry(3), func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Retry-After", "60")
		writeJSON(w, 429, `{"error":"too_many_requests","error_description":"client_id has exceeded its per-minute /oauth/token budget"}`)
	})

	start := time.Now()
	_, err := conn.Token(context.Background())
	var apiErr *connection.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want *APIError", err)
	}
	if !errors.Is(err, connection.ErrRateLimited) {
		t.Errorf("err should satisfy ErrRateLimited: %v", err)
	}
	if apiErr.RetryAfter != 60*time.Second {
		t.Errorf("RetryAfter = %s, want the 60s the server asked", apiErr.RetryAfter)
	}
	if atomic.LoadInt32(&hits) != 1 || time.Since(start) > time.Second {
		t.Errorf("hits = %d after %s; a 60 s wait must come back at once, once", hits, time.Since(start))
	}
}

func TestToken_ARefusedCredentialIsFinalAndNeverRetried(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		sentinel error
	}{
		{"wrong secret", 401, `{"error":"invalid_client","error_description":"Client authentication failed."}`, connection.ErrInvalidClient},
		{"subscription ended", 403, `{"error":"subscription_expired","message":"Your organization's subscription has expired.","expiredAt":"2026-10-31T00:00:00Z"}`, connection.ErrSubscriptionExpired},
		{"wrong scope", 400, `{"error":"invalid_scope"}`, connection.ErrInvalidScope},
		{"wrong resource", 400, `{"error":"invalid_grant"}`, connection.ErrInvalidGrant},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var hits int32
			conn := tokenEndpoint(t, fastRetry(3), func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&hits, 1)
				writeJSON(w, c.status, c.body)
			})
			_, err := conn.Token(context.Background())
			if !errors.Is(err, c.sentinel) {
				t.Errorf("err = %v, want %v", err, c.sentinel)
			}
			if atomic.LoadInt32(&hits) != 1 {
				t.Errorf("hits = %d, want 1: a refused credential is not retried", hits)
			}
		})
	}
}

func TestToken_SubscriptionExpiredCarriesTheDate(t *testing.T) {
	conn := tokenEndpoint(t, fastRetry(3), func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 403, `{"error":"subscription_expired","message":"ended","expiredAt":"2026-10-31T00:00:00Z"}`)
	})
	_, err := conn.Token(context.Background())
	var apiErr *connection.APIError
	if !errors.As(err, &apiErr) || apiErr.ExpiredAt == nil || apiErr.ExpiredAt.Year() != 2026 {
		t.Fatalf("err = %v, want an *APIError with ExpiredAt", err)
	}
}

func TestToken_RetriesAConnectionThatFailsBeforeAnAnswer(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			conn.Close() // reset with no answer
			return
		}
		writeJSON(w, 200, `{"access_token":"jwt","token_type":"Bearer","expires_in":60}`)
	}))
	t.Cleanup(srv.Close)
	conn, err := connection.New(connection.Config{ClientID: "a", ClientSecret: "b", AuthBase: srv.URL, Retry: fastRetry(3)})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := conn.Token(context.Background())
	if err != nil || tok != "jwt" {
		t.Fatalf("Token = %q, %v; want jwt after one retried reset", tok, err)
	}
}

func TestToken_ACancelledContextEndsTheRetryWait(t *testing.T) {
	conn := tokenEndpoint(t, connection.RetryConfig{MaxAttempts: 3, InitialBackoff: 10 * time.Second, MaxBackoff: 10 * time.Second},
		func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 503, `{"error":"temporarily_unavailable"}`) })

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := conn.Token(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the context's deadline", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("took %s; the wait must end with the context", time.Since(start))
	}
}

func TestValidateBaseURL(t *testing.T) {
	ok := []string{
		"https://api.signalplait.com/auth",
		"https://api.example.com/customer/v1",
		"http://localhost:8080/auth",
		"http://127.0.0.1:9999",
		"http://[::1]:9999",
	}
	for _, u := range ok {
		if err := connection.ValidateBaseURL("AuthBase", u); err != nil {
			t.Errorf("%s should be accepted: %v", u, err)
		}
	}
	bad := []string{
		"http://api.signalplait.com/auth",
		"http://10.0.0.5/auth",
		"ftp://api.signalplait.com",
		"api.signalplait.com/auth",
		"https://",
		"",
	}
	for _, u := range bad {
		if err := connection.ValidateBaseURL("AuthBase", u); err == nil {
			t.Errorf("%q should be refused", u)
		}
	}
}

func TestValidateBaseURL_NeverEchoesCredentialsInTheURL(t *testing.T) {
	err := connection.ValidateBaseURL("AuthBase", "http://admin:hunter2@example.com/auth")
	if err == nil {
		t.Fatal("expected a refusal")
	}
	if got := err.Error(); strings.Contains(got, "hunter2") {
		t.Errorf("the refusal leaks the URL's password: %s", got)
	}
}

func TestNew_RefusesAClearTextAuthBase(t *testing.T) {
	_, err := connection.New(connection.Config{ClientID: "a", ClientSecret: "b", AuthBase: "http://auth.example.com"})
	if err == nil {
		t.Fatal("a clear-text AuthBase must be refused: the secret travels in its Basic header")
	}
}

package connection_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/signal-plait/sp-golang-sdk/connection"
)

// tokenServer returns a fake auth server that:
//   - 200 with a 60-second token for valid creds (Basic + grant_type matches)
//   - 401 invalid_client otherwise
//
// It counts the number of exchanges so tests can assert cache behaviour.
type tokenServer struct {
	exchanges int32
	ttl       int64 // seconds
}

func (s *tokenServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&s.exchanges, 1)
		if r.URL.Path != "/oauth/token" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", 400)
			return
		}
		id, secret, ok := r.BasicAuth()
		if !ok || id != "spc_test" || secret != "sp_secret_test" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":"invalid_client"}`)
			return
		}
		if r.PostForm.Get("grant_type") != "client_credentials" {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"unsupported_grant_type"}`)
			return
		}
		ttl := s.ttl
		if ttl == 0 {
			ttl = 60
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"jwt-%d","token_type":"Bearer","expires_in":%d}`,
			atomic.LoadInt32(&s.exchanges), ttl)
	})
}

func newConn(t *testing.T, ts *tokenServer, dataHandler http.Handler) (connection.Connection, *httptest.Server) {
	t.Helper()
	return newConnRetry(t, ts, dataHandler, connection.RetryConfig{
		MaxAttempts:    3,
		InitialBackoff: 10 * time.Millisecond,
		MaxBackoff:     50 * time.Millisecond,
	})
}

func newConnRetry(t *testing.T, ts *tokenServer, dataHandler http.Handler, retry connection.RetryConfig) (connection.Connection, *httptest.Server) {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/oauth/token", ts.handler())
	if dataHandler != nil {
		mux.Handle("/api/", http.StripPrefix("/api", dataHandler))
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	conn, err := connection.New(connection.Config{
		ClientID:     "spc_test",
		ClientSecret: "sp_secret_test",
		AuthBase:     srv.URL,
		Retry:        retry,
	})
	if err != nil {
		t.Fatalf("connection.New: %v", err)
	}
	return conn, srv
}

func TestToken_ColdExchangeAndCache(t *testing.T) {
	ts := &tokenServer{ttl: 60}
	conn, _ := newConn(t, ts, nil)

	tok1, err := conn.Token(context.Background())
	if err != nil {
		t.Fatalf("first Token: %v", err)
	}
	tok2, err := conn.Token(context.Background())
	if err != nil {
		t.Fatalf("second Token: %v", err)
	}
	if tok1 != tok2 {
		t.Errorf("expected cached token reuse; got %q vs %q", tok1, tok2)
	}
	if got := atomic.LoadInt32(&ts.exchanges); got != 1 {
		t.Errorf("expected 1 exchange, got %d", got)
	}
}

func TestToken_RefreshPastEightyPercent(t *testing.T) {
	// 1-second TTL means refreshAt = +800ms; sleep 900ms then re-fetch.
	ts := &tokenServer{ttl: 1}
	conn, _ := newConn(t, ts, nil)

	_, err := conn.Token(context.Background())
	if err != nil {
		t.Fatalf("first Token: %v", err)
	}
	time.Sleep(900 * time.Millisecond)
	_, err = conn.Token(context.Background())
	if err != nil {
		t.Fatalf("second Token: %v", err)
	}
	if got := atomic.LoadInt32(&ts.exchanges); got != 2 {
		t.Errorf("expected 2 exchanges after refresh window, got %d", got)
	}
}

func TestToken_SingleflightAcrossConcurrentCallers(t *testing.T) {
	ts := &tokenServer{ttl: 60}
	conn, _ := newConn(t, ts, nil)

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := conn.Token(context.Background()); err != nil {
				t.Errorf("Token: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := atomic.LoadInt32(&ts.exchanges); got != 1 {
		t.Errorf("expected 1 exchange, got %d", got)
	}
}

func TestToken_InvalidClientErrorIsTyped(t *testing.T) {
	ts := &tokenServer{ttl: 60}
	srv := httptest.NewServer(ts.handler())
	t.Cleanup(srv.Close)

	conn, err := connection.New(connection.Config{
		ClientID:     "wrong",
		ClientSecret: "wrong",
		AuthBase:     srv.URL,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = conn.Token(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	var apiErr *connection.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %T (%v)", err, err)
	}
	if !errors.Is(apiErr, connection.ErrInvalidClient) {
		t.Errorf("expected ErrInvalidClient match; got code %q", apiErr.Code)
	}
}

func TestDo_401TriggersRefreshAndRetriesOnce(t *testing.T) {
	ts := &tokenServer{ttl: 60}
	var dataCalls int32
	dataHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&dataCalls, 1)
		// First call: 401. Second call: 200.
		if n == 1 {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":"invalid_token"}`)
			return
		}
		w.WriteHeader(200)
		w.Write([]byte("ok"))
	})
	conn, srv := newConn(t, ts, dataHandler)

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/something", nil)
	resp, err := conn.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
	if got := atomic.LoadInt32(&ts.exchanges); got != 2 {
		t.Errorf("expected 2 exchanges (initial + post-401 refresh), got %d", got)
	}
	if got := atomic.LoadInt32(&dataCalls); got != 2 {
		t.Errorf("expected 2 data calls (401 then 200), got %d", got)
	}
}

func TestDo_RetriesOn503AndSucceedsWithinBudget(t *testing.T) {
	ts := &tokenServer{ttl: 60}
	var n int32
	dataHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) < 3 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
		w.Write([]byte("ok"))
	})
	conn, srv := newConn(t, ts, dataHandler)

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/something", nil)
	resp, err := conn.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
	if atomic.LoadInt32(&n) != 3 {
		t.Errorf("expected 3 server hits, got %d", n)
	}
}

func TestDo_ReturnsLast503WhenBudgetExhausted(t *testing.T) {
	ts := &tokenServer{ttl: 60}
	dataHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
		fmt.Fprint(w, `{"error":"server_error","error_description":"down"}`)
	})
	conn, srv := newConn(t, ts, dataHandler)

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/something", nil)
	resp, err := conn.Do(req)
	if err != nil {
		t.Fatalf("Do returned err: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Errorf("expected last response to be 503, got %d", resp.StatusCode)
	}
}

func TestDo_Honors429RetryAfter(t *testing.T) {
	ts := &tokenServer{ttl: 60}
	var n int32
	dataHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return
		}
		w.WriteHeader(200)
	})
	conn, srv := newConn(t, ts, dataHandler)

	start := time.Now()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/something", nil)
	resp, err := conn.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
	if elapsed < 1*time.Second {
		t.Errorf("expected Retry-After to enforce >=1s wait, got %s", elapsed)
	}
}

func TestDo_DoesNotRetryOn400(t *testing.T) {
	ts := &tokenServer{ttl: 60}
	var n int32
	dataHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		w.WriteHeader(400)
		fmt.Fprint(w, `{"error":"invalid_request"}`)
	})
	conn, srv := newConn(t, ts, dataHandler)

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/something", nil)
	resp, err := conn.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("expected 400, got %d", resp.StatusCode)
	}
	if got := atomic.LoadInt32(&n); got != 1 {
		t.Errorf("expected 1 server hit (no retry), got %d", got)
	}
}

func TestDo_ContextCancelExitsBackoff(t *testing.T) {
	ts := &tokenServer{ttl: 60}
	dataHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
	})
	// A backoff far longer than the cancel, so the cancel always lands inside the wait.
	conn, srv := newConnRetry(t, ts, dataHandler, connection.RetryConfig{
		MaxAttempts:    3,
		InitialBackoff: 5 * time.Second,
		MaxBackoff:     5 * time.Second,
		Jitter:         0.01,
	})

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/something", nil)
	_, err := conn.Do(req)
	if err == nil {
		t.Fatal("expected error from context cancel")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}
}

func TestDo_RetryReplaysJSONBody(t *testing.T) {
	ts := &tokenServer{ttl: 60}
	var bodies []string
	var n int32
	dataHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		if atomic.AddInt32(&n, 1) == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
	})
	conn, srv := newConn(t, ts, dataHandler)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/x", strings.NewReader(`{"a":1}`))
	req.Header.Set("Content-Type", "application/json")
	// http.NewRequest with strings.Reader populates GetBody automatically.

	resp, err := conn.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if len(bodies) != 2 {
		t.Fatalf("expected 2 server bodies received, got %d", len(bodies))
	}
	if bodies[0] != bodies[1] {
		t.Errorf("expected identical bodies on retry: %q vs %q", bodies[0], bodies[1])
	}
}

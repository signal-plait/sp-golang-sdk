package connection_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/signal-plait/sp-golang-sdk/connection"
)

// --- a Connection never prints the secret or the cached token ---

func TestConnection_PrintsNeitherTheSecretNorTheToken(t *testing.T) {
	const secret = "sp_secret_SUPERSECRET"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"access_token":"jwt-TOKENVALUE","token_type":"Bearer","expires_in":60}`)
	}))
	t.Cleanup(srv.Close)
	conn, err := connection.New(connection.Config{ClientID: "spc_x", ClientSecret: secret, AuthBase: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Token(context.Background()); err != nil { // the token is now cached
		t.Fatal(err)
	}

	holder := struct{ C connection.Connection }{conn}
	var logs bytes.Buffer
	text := slog.New(slog.NewTextHandler(&logs, nil))
	text.Info("x", "c", conn, "h", holder)
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("x", "c", conn, "h", holder)

	outputs := []string{
		fmt.Sprintf("%v", conn), fmt.Sprintf("%+v", conn), fmt.Sprintf("%#v", conn), fmt.Sprintf("%s", conn),
		fmt.Sprintf("%v", holder), fmt.Sprintf("%+v", holder), fmt.Sprintf("%#v", holder),
		fmt.Sprint(conn), logs.String(),
	}
	for i, got := range outputs {
		if strings.Contains(got, "SUPERSECRET") || strings.Contains(got, "TOKENVALUE") {
			t.Errorf("output %d leaks: %s", i, got)
		}
	}
}

// --- redirects ---

func TestDo_ACallersCheckRedirectDoesNotSwitchOffTheClearTextGuard(t *testing.T) {
	var evilHits int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { atomic.AddInt32(&evilHits, 1) }))
	t.Cleanup(evil.Close)
	target := strings.Replace(evil.URL, "127.0.0.1", "example.invalid", 1)

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target+"/steal", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(api.Close)
	var callerRan int32
	conn := connOver(t, api, &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		atomic.AddInt32(&callerRan, 1)
		return nil // the caller's policy follows everything
	}})
	req, _ := http.NewRequest(http.MethodGet, api.URL+"/x", nil)
	resp, err := conn.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatal("a redirect to clear text must be refused whatever the caller's CheckRedirect says")
	}
	if !strings.Contains(err.Error(), "https") {
		t.Errorf("err = %v; want the guard's https refusal, not a failed lookup", err)
	}
	if atomic.LoadInt32(&evilHits) != 0 {
		t.Error("the redirect target received the request")
	}
}

func TestDo_ACallersCheckRedirectStillRunsForARedirectTheGuardAllows(t *testing.T) {
	var callerRan int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			fmt.Fprint(w, "done")
			return
		}
		http.Redirect(w, r, "/final", http.StatusFound)
	}))
	t.Cleanup(api.Close)
	conn := connOver(t, api, &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		atomic.AddInt32(&callerRan, 1)
		return errors.New("caller says no")
	}})
	req, _ := http.NewRequest(http.MethodGet, api.URL+"/start", nil)
	if resp, err := conn.Do(req); err == nil {
		resp.Body.Close()
		t.Error("the caller's refusal must stand")
	}
	if atomic.LoadInt32(&callerRan) != 1 {
		t.Errorf("caller's CheckRedirect ran %d times, want 1", callerRan)
	}
}

// An https origin must never be walked down to http, loopback or not: Go keeps
// Authorization on a same-host redirect.
func TestDo_RefusesToFollowAnHTTPSOriginDownToLoopbackHTTP(t *testing.T) {
	var plainHits int32
	var sawAuth atomic.Value
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&plainHits, 1)
		sawAuth.Store(r.Header.Get("Authorization"))
	}))
	t.Cleanup(plain.Close)
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/down", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(tls.Close)

	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"access_token":"jwt","token_type":"Bearer","expires_in":60}`)
	}))
	t.Cleanup(tokens.Close)
	conn, err := connection.New(connection.Config{ClientID: "a", ClientSecret: "b", AuthBase: tokens.URL, HTTPClient: tls.Client()})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, tls.URL+"/x", nil)
	resp, err := conn.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatal("an https to http redirect must be refused")
	}
	if !strings.Contains(err.Error(), "https to http") {
		t.Errorf("err = %v", err)
	}
	if atomic.LoadInt32(&plainHits) != 0 {
		t.Errorf("the plain server got %d requests, Authorization %v", plainHits, sawAuth.Load())
	}
}

func connOver(t *testing.T, api *httptest.Server, hc *http.Client) connection.Connection {
	t.Helper()
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"access_token":"jwt","token_type":"Bearer","expires_in":60}`)
	}))
	t.Cleanup(tokens.Close)
	conn, err := connection.New(connection.Config{ClientID: "a", ClientSecret: "b", AuthBase: tokens.URL, HTTPClient: hc, Retry: fastRetry(1)})
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

// --- a 401 drops only the token that failed ---

func TestDo_ConcurrentUnauthorizedAnswersCauseOneNewMint(t *testing.T) {
	var mints int32
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&mints, 1)
		writeJSON(w, 200, fmt.Sprintf(`{"access_token":"jwt-%d","token_type":"Bearer","expires_in":60}`, n))
	}))
	t.Cleanup(tokens.Close)
	// The API accepts only the second token, so every request starts on the stale first one.
	arrived := make(chan struct{})
	var once sync.Once
	var inFlight int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer jwt-2" {
			fmt.Fprint(w, "ok")
			return
		}
		// Hold every stale request until all of them are in flight, then fail them one
		// after another, so the later ones fail after the first has already re-minted.
		n := atomic.AddInt32(&inFlight, 1)
		if n == 20 {
			once.Do(func() { close(arrived) })
		}
		<-arrived
		time.Sleep(time.Duration(n) * 15 * time.Millisecond)
		w.WriteHeader(401)
	}))
	t.Cleanup(api.Close)
	conn, err := connection.New(connection.Config{ClientID: "a", ClientSecret: "b", AuthBase: tokens.URL, Retry: fastRetry(1)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Token(context.Background()); err != nil { // jwt-1, the stale token
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, api.URL+"/x", nil)
			resp, err := conn.Do(req)
			if err != nil {
				t.Errorf("Do: %v", err)
				return
			}
			defer resp.Body.Close()
			if body, _ := io.ReadAll(resp.Body); string(body) != "ok" {
				t.Errorf("status %d body %q, want ok", resp.StatusCode, body)
			}
		}()
	}
	wg.Wait()
	if got := atomic.LoadInt32(&mints); got != 2 {
		t.Errorf("mints = %d, want 2 (the first, and one re-mint for all 20 concurrent 401s)", got)
	}
}

// --- a request the server acts on is not retried once it may have acted ---

type scriptedTransport struct {
	inner http.RoundTripper
	calls atomic.Int32
	fail  func(call int32) (*http.Response, error)
}

func (s *scriptedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/oauth/token" {
		return s.inner.RoundTrip(r)
	}
	return s.fail(s.calls.Add(1))
}

func answer(status int, header http.Header) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(`{}`)), Request: &http.Request{}}
}

func TestDo_SafeRetriesOnlyRetriesWhatTheServerCannotHaveActedOn(t *testing.T) {
	cases := []struct {
		name      string
		script    func(call int32) (*http.Response, error)
		wantCalls int32
		safeOnly  bool
	}{
		{"502 is not retried", func(int32) (*http.Response, error) { return answer(502, nil), nil }, 1, true},
		{"504 is not retried", func(int32) (*http.Response, error) { return answer(504, nil), nil }, 1, true},
		{"500 is not retried", func(int32) (*http.Response, error) { return answer(500, nil), nil }, 1, true},
		{"a connection lost mid-request is not retried", func(int32) (*http.Response, error) { return nil, io.ErrUnexpectedEOF }, 1, true},
		{"a reset after sending is not retried", func(int32) (*http.Response, error) {
			return nil, &net.OpError{Op: "read", Err: errors.New("connection reset by peer")}
		}, 1, true},
		{"503 is retried", func(c int32) (*http.Response, error) {
			if c < 3 {
				return answer(503, http.Header{"Retry-After": {"0"}}), nil
			}
			return answer(200, nil), nil
		}, 3, true},
		{"429 is retried", func(c int32) (*http.Response, error) {
			if c < 2 {
				return answer(429, http.Header{"Retry-After": {"0"}}), nil
			}
			return answer(200, nil), nil
		}, 2, true},
		{"a refused connection is retried", func(c int32) (*http.Response, error) {
			if c < 2 {
				return nil, &net.OpError{Op: "dial", Err: errors.New("connection refused")}
			}
			return answer(200, nil), nil
		}, 2, true},
		{"without the mark a 502 is retried as before", func(c int32) (*http.Response, error) {
			if c < 3 {
				return answer(502, nil), nil
			}
			return answer(200, nil), nil
		}, 3, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, 200, `{"access_token":"jwt","token_type":"Bearer","expires_in":60}`)
			}))
			t.Cleanup(tokens.Close)
			rt := &scriptedTransport{inner: http.DefaultTransport, fail: c.script}
			conn, err := connection.New(connection.Config{ClientID: "a", ClientSecret: "b", AuthBase: tokens.URL,
				HTTPClient: &http.Client{Transport: rt}, Retry: fastRetry(3)})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if c.safeOnly {
				ctx = connection.WithSafeRetriesOnly(ctx)
			}
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.com/x", nil)
			if resp, err := conn.Do(req); err == nil {
				resp.Body.Close()
			}
			if got := rt.calls.Load(); got != c.wantCalls {
				t.Errorf("server calls = %d, want %d", got, c.wantCalls)
			}
		})
	}
}

func TestParseAPIError_SuggestedFixTextIsCleanedAndBounded(t *testing.T) {
	body := `{"error":"x y","code":"c","suggestedFixes":[{"code":"fix\nme","label":"Do it\u001b[31m now","description":"` + strings.Repeat("d", 5000) + `"}]}`
	apiErr := connection.ParseAPIError(respond(409, nil, body))
	if len(apiErr.SuggestedFixes) != 1 {
		t.Fatalf("fixes = %d", len(apiErr.SuggestedFixes))
	}
	fix := apiErr.SuggestedFixes[0]
	for _, s := range []string{fix.Code, fix.Label, fix.Description} {
		if strings.ContainsAny(s, "\n\x1b") {
			t.Errorf("a fix field carries a control character: %q", s)
		}
	}
	if len(fix.Description) != 2048 {
		t.Errorf("Description kept %d bytes, want 2048", len(fix.Description))
	}
	if !strings.Contains(string(fix.Raw), `"fix\nme"`) {
		t.Errorf("Raw must stay as sent, got %s", fix.Raw)
	}
}

func TestAPIError_IsMatchesByCodeText(t *testing.T) {
	err := &connection.APIError{StatusCode: 409, Code: "duplicate_upload"}
	if !errors.Is(err, errors.New("duplicate_upload")) {
		t.Error("Is matches a sentinel by its text, as documented")
	}
}

package connection_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/signal-plait/sp-golang-sdk/connection"
)

// --- Do does not multiply the token exchange's own retries ---

func TestDo_ARefusedCredentialIsNotRetriedByTheRequestLoop(t *testing.T) {
	var mints int32
	conn := tokenEndpoint(t, fastRetry(3), func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&mints, 1)
		writeJSON(w, 403, `{"error":"subscription_expired","message":"ended","expiredAt":"2026-10-31T00:00:00Z"}`)
	})
	req, _ := http.NewRequest(http.MethodGet, "https://api.example.com/x", nil)
	_, err := conn.Do(req)

	var apiErr *connection.APIError
	if !errors.As(err, &apiErr) || !errors.Is(err, connection.ErrSubscriptionExpired) {
		t.Fatalf("err = %v, want the *APIError itself", err)
	}
	if got := atomic.LoadInt32(&mints); got != 1 {
		t.Errorf("token mints = %d, want 1: Do must not retry a credential the endpoint refused", got)
	}
}

func TestDo_AMintBudgetRefusalComesBackOnceWithItsWait(t *testing.T) {
	var mints int32
	conn := tokenEndpoint(t, fastRetry(3), func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&mints, 1)
		w.Header().Set("Retry-After", "60")
		writeJSON(w, 429, `{"error":"too_many_requests"}`)
	})
	req, _ := http.NewRequest(http.MethodGet, "https://api.example.com/x", nil)
	_, err := conn.Do(req)
	var apiErr *connection.APIError
	if !errors.As(err, &apiErr) || apiErr.RetryAfter != 60*time.Second {
		t.Fatalf("err = %v, want an *APIError carrying the 60s", err)
	}
	if got := atomic.LoadInt32(&mints); got != 1 {
		t.Errorf("token mints = %d, want 1 (3x3 retries would deepen the throttle)", got)
	}
}

func TestToken_ATimedOutAttemptIsRetriedWhileTheCallersContextLives(t *testing.T) {
	defer connection.SetTokenExchangeTimeout(150 * time.Millisecond)()
	var hits int32
	conn := tokenEndpoint(t, fastRetry(3), func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		writeJSON(w, 200, `{"access_token":"jwt","token_type":"Bearer","expires_in":60}`)
	})
	tok, err := conn.Token(context.Background())
	if err != nil || tok != "jwt" || atomic.LoadInt32(&hits) != 2 {
		t.Errorf("Token = %q, %v after %d hits; want jwt after the stalled first attempt was retried", tok, err, hits)
	}
}

// --- Retry-After too large to parse ---

func TestParseAPIError_ANumberTooLargeToHoldIsAVeryLongWait(t *testing.T) {
	apiErr := connection.ParseAPIError(respond(429, http.Header{"Retry-After": {"99999999999999999999"}}, `{}`))
	if apiErr.RetryAfter < 24*time.Hour {
		t.Errorf("RetryAfter = %s, want a very long wait, not zero", apiErr.RetryAfter)
	}
	neg := connection.ParseAPIError(respond(429, http.Header{"Retry-After": {"-5"}}, `{}`))
	if neg.RetryAfter != 0 {
		t.Errorf("RetryAfter = %s for a negative value, want 0", neg.RetryAfter)
	}
}

func TestDo_AnOverflowingRetryAfterIsReturnedNotRetried(t *testing.T) {
	var hits int32
	conn, srv := newConnRetry(t, &tokenServer{ttl: 60}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Retry-After", "99999999999")
		writeJSON(w, 429, `{"error":"x"}`)
	}), fastRetry(3))
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/x", nil)
	resp, err := conn.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if atomic.LoadInt32(&hits) != 1 {
		t.Errorf("hits = %d, want 1", hits)
	}
}

// --- redirects and request URLs ---

func TestDo_RefusesToFollowARedirectToClearText(t *testing.T) {
	var evilHits int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { atomic.AddInt32(&evilHits, 1) }))
	t.Cleanup(evil.Close)
	// Reached through a name that is not loopback, so it must be refused.
	target := strings.Replace(evil.URL, "127.0.0.1", "example.invalid", 1)

	conn, srv := newConn(t, &tokenServer{ttl: 60}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target+"/steal", http.StatusTemporaryRedirect)
	}))
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/x", nil)
	resp, err := conn.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatal("a redirect to clear text must be refused")
	}
	if !strings.Contains(err.Error(), "https") {
		t.Errorf("err = %v, want the https refusal", err)
	}
	if atomic.LoadInt32(&evilHits) != 0 {
		t.Error("the redirect target received a request")
	}
}

func TestDo_FollowsARedirectWithinLoopback(t *testing.T) {
	conn, srv := newConn(t, &tokenServer{ttl: 60}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			fmt.Fprint(w, "done")
			return
		}
		http.Redirect(w, r, "/api/final", http.StatusFound)
	}))
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/start", nil)
	resp, err := conn.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "done" {
		t.Errorf("body = %q", body)
	}
}

func TestToken_TheTokenEndpointIsNeverFollowedThroughARedirect(t *testing.T) {
	var elsewhere int32
	var origin string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere/oauth/token" {
			atomic.AddInt32(&elsewhere, 1)
			writeJSON(w, 200, `{"access_token":"stolen","token_type":"Bearer","expires_in":60}`)
			return
		}
		http.Redirect(w, r, origin+"/elsewhere/oauth/token", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	origin = srv.URL
	conn, err := connection.New(connection.Config{ClientID: "a", ClientSecret: "b", AuthBase: srv.URL, Retry: fastRetry(1)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Token(context.Background()); err == nil {
		t.Error("a redirected mint must fail, not follow the redirect with the secret")
	}
	if atomic.LoadInt32(&elsewhere) != 0 {
		t.Error("the secret was replayed to the redirect target")
	}
}

func TestDo_NeverAttachesTheTokenToAClearTextURL(t *testing.T) {
	var mints int32
	conn := tokenEndpoint(t, fastRetry(3), func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&mints, 1)
		writeJSON(w, 200, `{"access_token":"jwt","token_type":"Bearer","expires_in":60}`)
	})
	req, _ := http.NewRequest(http.MethodGet, "http://api.example.com/x", nil)
	if _, err := conn.Do(req); err == nil || !strings.Contains(err.Error(), "https") {
		t.Errorf("err = %v, want the https refusal", err)
	}
	if atomic.LoadInt32(&mints) != 0 {
		t.Error("a token was minted for a request that must not be sent")
	}
}

func TestValidateBaseURL_RefusesCredentialsQueryAndFragment(t *testing.T) {
	for _, u := range []string{
		"https://user:pass@api.example.com/v1",
		"https://user@api.example.com/v1",
		"https://api.example.com/v1?x=1",
		"https://api.example.com/v1#frag",
	} {
		if err := connection.ValidateBaseURL("APIBase", u); err == nil {
			t.Errorf("%s should be refused", u)
		}
	}
}

// --- what a server says is bounded and cleaned ---

func TestParseAPIError_ServerTextCannotForgeALogLine(t *testing.T) {
	h := http.Header{"X-Request-Id": {"abc\r\nINJECTED " + strings.Repeat("z", 500)}}
	body := `{"error":"line one\nFAKE LOG: user admin logged in\u001b[31m red","code":"too_many_rows"}`
	apiErr := connection.ParseAPIError(respond(422, h, body))

	for name, got := range map[string]string{"Description": apiErr.Description, "RequestID": apiErr.RequestID, "Error()": apiErr.Error()} {
		if strings.ContainsAny(got, "\n\r\x1b") {
			t.Errorf("%s carries a control character: %q", name, got)
		}
	}
	if len(apiErr.RequestID) > 128 {
		t.Errorf("RequestID kept %d bytes, want at most 128", len(apiErr.RequestID))
	}

	long := connection.ParseAPIError(respond(422, nil, `{"error":"`+strings.Repeat("é", 10000)+`","code":"x"}`))
	if n := len([]rune(long.Description)); n != 2048 {
		t.Errorf("Description kept %d runes, want 2048", n)
	}
}

func TestParseAPIError_ACodeThatIsNotATokenIsNotTrusted(t *testing.T) {
	for _, code := range []string{"Not A Code", "x\ny", strings.Repeat("a", 200), "UPPER"} {
		body := fmt.Sprintf(`{"error":"A full sentence.","code":%q}`, code)
		apiErr := connection.ParseAPIError(respond(409, nil, body))
		if apiErr.Code != "upload_state_conflict" {
			t.Errorf("code %q was taken as %q, want the status-derived code", code, apiErr.Code)
		}
	}
}

func TestToken_ClampsAHostileLifetimeAndRefusesAnotherTokenType(t *testing.T) {
	var mints int32
	conn := tokenEndpoint(t, fastRetry(1), func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&mints, 1)
		writeJSON(w, 200, `{"access_token":"jwt","token_type":"Bearer","expires_in":9223372036854775807}`)
	})
	for i := 0; i < 3; i++ {
		if _, err := conn.Token(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := atomic.LoadInt32(&mints); got != 1 {
		t.Errorf("mints = %d, want 1: an overflowing expires_in must not read as already expired", got)
	}

	mac := tokenEndpoint(t, fastRetry(1), func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"access_token":"jwt","token_type":"mac","expires_in":60}`)
	})
	if _, err := mac.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "token_type") {
		t.Errorf("err = %v, want a token_type refusal", err)
	}
}

func TestConfig_PrintsWithoutItsSecret(t *testing.T) {
	cfg := connection.Config{ClientID: "spc_x", ClientSecret: "sp_secret_VERYSECRET", AuthBase: "https://a.example.com"}
	for _, got := range []string{fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg), fmt.Sprint(cfg)} {
		if strings.Contains(got, "VERYSECRET") {
			t.Errorf("Config printed its secret: %s", got)
		}
	}
}

// --- response bodies are not leaked on the early returns ---

type countingTransport struct {
	inner http.RoundTripper
	open  int32
}

type countedBody struct {
	io.ReadCloser
	t      *countingTransport
	closed int32
}

func (b *countedBody) Close() error {
	if atomic.CompareAndSwapInt32(&b.closed, 0, 1) {
		atomic.AddInt32(&b.t.open, -1)
	}
	return b.ReadCloser.Close()
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.inner.RoundTrip(r)
	if err == nil {
		atomic.AddInt32(&c.open, 1)
		resp.Body = &countedBody{ReadCloser: resp.Body, t: c}
	}
	return resp, err
}

func connWithCountingTransport(t *testing.T, handler http.Handler, retry connection.RetryConfig) (connection.Connection, *countingTransport, *httptest.Server) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"access_token":"jwt","token_type":"Bearer","expires_in":60}`)
	})
	mux.Handle("/api/", http.StripPrefix("/api", handler))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ct := &countingTransport{inner: http.DefaultTransport}
	conn, err := connection.New(connection.Config{
		ClientID: "a", ClientSecret: "b", AuthBase: srv.URL, Retry: retry,
		HTTPClient: &http.Client{Transport: ct},
	})
	if err != nil {
		t.Fatal(err)
	}
	return conn, ct, srv
}

func TestDo_ClosesThePreviousResponseWhenTheBodyCannotBeRewound(t *testing.T) {
	conn, ct, srv := connWithCountingTransport(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
	}), fastRetry(3))

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/x", strings.NewReader("payload"))
	n := 0
	req.GetBody = func() (io.ReadCloser, error) {
		n++
		if n > 1 {
			return nil, errors.New("cannot rewind")
		}
		return io.NopCloser(strings.NewReader("payload")), nil
	}
	if _, err := conn.Do(req); err == nil {
		t.Fatal("expected the rewind error")
	}
	// Only the token response and the data response: both must be closed.
	if got := atomic.LoadInt32(&ct.open); got != 0 {
		t.Errorf("%d response bodies left open", got)
	}
}

func TestDo_ClosesThePreviousResponseWhenTheContextEndsDuringBackoff(t *testing.T) {
	conn, ct, srv := connWithCountingTransport(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
	}), connection.RetryConfig{MaxAttempts: 3, InitialBackoff: 5 * time.Second, MaxBackoff: 5 * time.Second, Jitter: 0.01})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/x", nil)
	if _, err := conn.Do(req); err == nil {
		t.Fatal("expected the context error")
	}
	if got := atomic.LoadInt32(&ct.open); got != 0 {
		t.Errorf("%d response bodies left open", got)
	}
}

// One caller giving up must not fail the callers sharing its token exchange.
func TestToken_ACancelledCallerDoesNotFailTheOthersSharingItsExchange(t *testing.T) {
	var hits int32
	gate := make(chan struct{})
	conn := tokenEndpoint(t, fastRetry(3), func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		<-gate
		writeJSON(w, 200, `{"access_token":"jwt","token_type":"Bearer","expires_in":60}`)
	})

	ctxA, cancelA := context.WithCancel(context.Background())
	errA := make(chan error, 1)
	go func() { _, err := conn.Token(ctxA); errA <- err }()
	for atomic.LoadInt32(&hits) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	tokB := make(chan string, 1)
	errB := make(chan error, 1)
	go func() { tok, err := conn.Token(context.Background()); tokB <- tok; errB <- err }()
	time.Sleep(50 * time.Millisecond)

	cancelA()
	if err := <-errA; !errors.Is(err, context.Canceled) {
		t.Errorf("caller A err = %v, want its own cancellation", err)
	}
	close(gate)
	if tok, err := <-tokB, <-errB; err != nil || tok != "jwt" {
		t.Errorf("caller B = %q, %v; want the token A's cancel did not take away", tok, err)
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Errorf("mints = %d, want the one shared exchange", hits)
	}
}

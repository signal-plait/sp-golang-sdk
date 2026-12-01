package connection_test

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/signal-plait/sp-golang-sdk/connection"
)

// A refusal that sending again cannot cure must not be retried.
func TestDo_ARefusedRedirectIsNotRetried(t *testing.T) {
	var originHits int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&originHits, 1)
		http.Redirect(w, r, "http://example.invalid/steal", http.StatusFound)
	}))
	t.Cleanup(api.Close)
	conn := connOverRetry(t, api, fastRetry(3))
	req, _ := http.NewRequest(http.MethodGet, api.URL+"/x", nil)
	if resp, err := conn.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("expected the guard's refusal")
	}
	if got := atomic.LoadInt32(&originHits); got != 1 {
		t.Errorf("origin hits = %d, want 1: a refused redirect is final", got)
	}
}

func connOverRetry(t *testing.T, api *httptest.Server, retry connection.RetryConfig) connection.Connection {
	t.Helper()
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"access_token":"jwt","token_type":"Bearer","expires_in":60}`)
	}))
	t.Cleanup(tokens.Close)
	conn, err := connection.New(connection.Config{ClientID: "a", ClientSecret: "b", AuthBase: tokens.URL, Retry: retry})
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestDo_ACertificateThatDoesNotVerifyIsNotRetried(t *testing.T) {
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"access_token":"jwt","token_type":"Bearer","expires_in":60}`)
	}))
	t.Cleanup(tokens.Close)
	rt := &scriptedTransport{inner: http.DefaultTransport, fail: func(int32) (*http.Response, error) {
		return nil, &tls.CertificateVerificationError{Err: errors.New("x509: certificate signed by unknown authority")}
	}}
	conn, err := connection.New(connection.Config{ClientID: "a", ClientSecret: "b", AuthBase: tokens.URL, HTTPClient: &http.Client{Transport: rt}, Retry: fastRetry(3)})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://api.example.com/x", nil)
	if _, err := conn.Do(req); err == nil {
		t.Fatal("expected the verification failure")
	}
	if got := rt.calls.Load(); got != 1 {
		t.Errorf("attempts = %d, want 1", got)
	}
}

// A request that is not a GET is never followed through a redirect: a 307
// would replay the body at the target, a 302 would make it a GET whose answer
// could be mistaken for the request's own.
func TestDo_ARequestWithABodyIsNeverFollowedThroughARedirect(t *testing.T) {
	var targetHits int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			atomic.AddInt32(&targetHits, 1)
			writeJSON(w, 200, `{"state":"STORED"}`)
			return
		}
		http.Redirect(w, r, "/target", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(api.Close)
	conn := connOverRetry(t, api, fastRetry(1))
	for _, status := range []int{301, 302, 303, 307, 308} {
		req, _ := http.NewRequest(http.MethodPut, api.URL+"/up", strings.NewReader("file contents"))
		resp, err := conn.Do(req)
		if err != nil {
			t.Fatalf("%d: %v", status, err)
		}
		resp.Body.Close()
		if resp.StatusCode != 307 {
			t.Errorf("status = %d, want the 307 handed back unfollowed", resp.StatusCode)
		}
	}
	if atomic.LoadInt32(&targetHits) != 0 {
		t.Error("a redirect of a PUT was followed")
	}
}

func TestDo_AMarkedRequestIsNeverFollowedThroughARedirect(t *testing.T) {
	var targetHits int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			atomic.AddInt32(&targetHits, 1)
			return
		}
		http.Redirect(w, r, "/target", http.StatusFound)
	}))
	t.Cleanup(api.Close)
	conn := connOverRetry(t, api, fastRetry(1))
	req, _ := http.NewRequestWithContext(connection.WithSafeRetriesOnly(t.Context()), http.MethodGet, api.URL+"/x", nil)
	resp, err := conn.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 302 || atomic.LoadInt32(&targetHits) != 0 {
		t.Errorf("status %d, target hits %d; the first hop was delivered, so nothing may follow", resp.StatusCode, targetHits)
	}
}

func TestDo_ARetryAfterOfZeroStillSpacesTheAttempts(t *testing.T) {
	var times []time.Time
	conn, srv := newConnRetry(t, &tokenServer{ttl: 60}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		times = append(times, time.Now())
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(503)
	}), connection.RetryConfig{MaxAttempts: 3, InitialBackoff: 100 * time.Millisecond, MaxBackoff: 100 * time.Millisecond, Jitter: 0.01})
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/x", nil)
	resp, err := conn.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(times) != 3 {
		t.Fatalf("attempts = %d", len(times))
	}
	for i := 1; i < len(times); i++ {
		if gap := times[i].Sub(times[i-1]); gap < 80*time.Millisecond {
			t.Errorf("gap %d = %s: Retry-After: 0 must not mean back to back", i, gap)
		}
	}
}

func TestParseAPIError_LineSeparatorsAndBidiControlsAreCleaned(t *testing.T) {
	body := `{"error":"ok FAKE LINE‮evil⁦x","code":"c"}`
	got := connection.ParseAPIError(respond(409, nil, body)).Description
	if strings.ContainsAny(got, "  ‮⁦") {
		t.Errorf("Description keeps a separator or bidi control: %q", got)
	}
}

func TestParseAPIError_BodyIsCutOnACharacterAndDecodeReadsMoreThanBodyKeeps(t *testing.T) {
	// A multi-byte character straddles the 8192-byte cut.
	prefix := `{"error":"x y z","code":"duplicate_upload","pad":"`
	pad := strings.Repeat("a", 8191-len(prefix)) // the next two bytes, é, straddle the cut at 8192
	body := prefix + pad + `é","duplicate":{"fileId":"b71e4c08-2a93-4f5d-8e10-6c2af9d31b57","fileName":"a.csv"}}`
	apiErr := connection.ParseAPIError(respond(409, nil, body))
	if !utf8.ValidString(apiErr.Body) || len(apiErr.Body) > 8192 {
		t.Errorf("Body is %d bytes, valid UTF-8 %v", len(apiErr.Body), utf8.ValidString(apiErr.Body))
	}
	var out struct {
		Duplicate struct{ FileName string } `json:"duplicate"`
	}
	if err := apiErr.Decode(&out); err != nil || out.Duplicate.FileName != "a.csv" {
		t.Errorf("Decode of a body past 8 KB: %v, %+v", err, out)
	}
}

func TestValidateBaseURL_LoopbackNamesAreCaseAndDotInsensitive(t *testing.T) {
	for _, u := range []string{"http://LocalHost:8080", "http://localhost.:8080", "http://LOCALHOST"} {
		if err := connection.ValidateBaseURL("APIBase", u); err != nil {
			t.Errorf("%s should be accepted: %v", u, err)
		}
	}
	for _, u := range []string{"http://localhost.evil.com", "http://notlocalhost"} {
		if err := connection.ValidateBaseURL("APIBase", u); err == nil {
			t.Errorf("%s should be refused", u)
		}
	}
}

func TestConfig_IsRedactedInJSONAndSlog(t *testing.T) {
	cfg := connection.Config{ClientID: "spc_x", ClientSecret: "sp_secret_SUPERSECRET", AuthBase: "https://a.example.com"}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("x", "cfg", cfg)
	slog.New(slog.NewTextHandler(&logs, nil)).Info("x", "cfg", cfg)
	for _, got := range []string{string(raw), logs.String(), fmt.Sprintf("%v", struct{ C connection.Config }{cfg})} {
		if strings.Contains(got, "SUPERSECRET") {
			t.Errorf("leaks: %s", got)
		}
	}
	if !strings.Contains(string(raw), "spc_x") {
		t.Errorf("the id should still show: %s", raw)
	}
}

var _ = io.EOF

func TestParseAPIError_AnInvalidByteEarlyInABigBodyDoesNotShrinkIt(t *testing.T) {
	body := `{"error":"x y z","code":"too_many_rows","note":"` + "\xff" + strings.Repeat("a", 20000) + `"}`
	apiErr := connection.ParseAPIError(respond(422, nil, body))
	if len(apiErr.Body) != 8192 {
		t.Errorf("Body is %d bytes, want the full 8192: the server's own bad byte is not a cut character", len(apiErr.Body))
	}
}

func TestParseAPIError_KeepsJoinersAndStripsOtherFormatControls(t *testing.T) {
	got := connection.ParseAPIError(respond(409, nil, `{"error":"a\u200db\u200cc\u202ed","code":"c"}`)).Description
	if got != "a\u200db\u200cc d" {
		t.Errorf("Description = %q, want the joiners kept and the bidi override replaced", got)
	}
}

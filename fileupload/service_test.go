package fileupload_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/signal-plait/sp-golang-sdk/connection"
	"github.com/signal-plait/sp-golang-sdk/fileupload"
)

// testServer wires a fake auth + customer API under one mux. Handlers
// are set per test; nil handlers return 500 to fail loudly.
type testServer struct {
	srv        *httptest.Server
	uploadInit http.HandlerFunc
	uploadData http.HandlerFunc
	uploadStat http.HandlerFunc
}

func newFixture(t *testing.T, ts *testServer) (fileupload.Service, *testServer) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"jwt","token_type":"Bearer","expires_in":60}`)
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api")
		switch {
		case strings.HasSuffix(path, "/uploads/init"):
			must(t, ts.uploadInit, "uploadInit")(w, r)
		case strings.HasSuffix(path, "/status"):
			must(t, ts.uploadStat, "uploadStat")(w, r)
		case strings.HasSuffix(path, "/data"):
			must(t, ts.uploadData, "uploadData")(w, r)
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ts.srv = srv

	conn, err := connection.New(connection.Config{
		ClientID:     "spc_test",
		ClientSecret: "sp_secret_test",
		AuthBase:     srv.URL,
	})
	if err != nil {
		t.Fatalf("connection.New: %v", err)
	}
	return fileupload.New(conn, srv.URL+"/api"), ts
}

func must(t *testing.T, h http.HandlerFunc, name string) http.HandlerFunc {
	if h != nil {
		return h
	}
	return func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected handler call: %s", name)
		http.Error(w, "no handler", http.StatusInternalServerError)
	}
}

func TestUploadFile_RunsInitThenDataAndSendsExpectedHeaders(t *testing.T) {
	clientID, tenantID := uuid.New(), uuid.New()
	var (
		initCalls, dataCalls int32
		seenIdempotencyKey   string
		seenContentType      string
		seenDigest           string
		seenContentLength    int64
		seenBody             []byte
	)

	ts := &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&initCalls, 1)
			if r.Method != http.MethodPost {
				t.Errorf("init: expected POST, got %s", r.Method)
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&dataCalls, 1)
			if r.Method != http.MethodPut {
				t.Errorf("data: expected PUT, got %s", r.Method)
			}
			seenIdempotencyKey = r.Header.Get("Idempotency-Key")
			seenContentType = r.Header.Get("Content-Type")
			seenDigest = r.Header.Get("Digest")
			seenContentLength = r.ContentLength
			seenBody, _ = io.ReadAll(r.Body)
			fmt.Fprint(w, `{"state":"STORED","bytesReceived":11,"etag":"v1"}`)
		},
	}
	svc, _ := newFixture(t, ts)

	body := bytes.NewReader([]byte("hello,world"))
	resp, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID:       clientID,
		TenantID:       tenantID,
		Filename:       "hello.csv",
		Body:           body,
		ComputeDigest:  true,
		IdempotencyKey: "fixed-key",
	})
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if resp.State != fileupload.StateStored {
		t.Errorf("expected STORED, got %q", resp.State)
	}
	if atomic.LoadInt32(&initCalls) != 1 {
		t.Errorf("expected 1 init call, got %d", initCalls)
	}
	if atomic.LoadInt32(&dataCalls) != 1 {
		t.Errorf("expected 1 data call, got %d", dataCalls)
	}
	if seenIdempotencyKey != "fixed-key" {
		t.Errorf("expected Idempotency-Key=fixed-key, got %q", seenIdempotencyKey)
	}
	if seenContentType != "text/csv" {
		t.Errorf("expected Content-Type=text/csv (auto), got %q", seenContentType)
	}
	if seenContentLength != 11 {
		t.Errorf("expected Content-Length=11 (auto), got %d", seenContentLength)
	}
	if !strings.HasPrefix(seenDigest, "SHA-256=") {
		t.Errorf("expected SHA-256 digest header, got %q", seenDigest)
	}
	if string(seenBody) != "hello,world" {
		t.Errorf("server got body %q, want %q", seenBody, "hello,world")
	}
}

func TestUploadFile_AutoDetectsContentTypeFromExtension(t *testing.T) {
	clientID, tenantID := uuid.New(), uuid.New()
	cases := []struct {
		filename     string
		expectedType string
	}{
		{"daily.csv", "text/csv"},
		{"daily.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
	}

	for _, c := range cases {
		t.Run(c.filename, func(t *testing.T) {
			var seenContentType string
			ts := &testServer{
				uploadInit: func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d35"}`)
				},
				uploadData: func(w http.ResponseWriter, r *http.Request) {
					seenContentType = r.Header.Get("Content-Type")
					fmt.Fprint(w, `{"state":"STORED","bytesReceived":1,"etag":"v1"}`)
				},
			}
			svc, _ := newFixture(t, ts)

			_, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
				ClientID: clientID,
				TenantID: tenantID,
				Filename: c.filename,
				Body:     bytes.NewReader([]byte("x")),
			})
			if err != nil {
				t.Fatalf("UploadFile: %v", err)
			}
			if seenContentType != c.expectedType {
				t.Errorf("filename %q: expected Content-Type %q, got %q", c.filename, c.expectedType, seenContentType)
			}
		})
	}
}

func TestUploadFile_BlockedReturnsFileRejected(t *testing.T) {
	clientID, tenantID := uuid.New(), uuid.New()

	ts := &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d36"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"state":"BLOCKED","bytesReceived":0,"verdict":"infected","reason":"av-positive"}`)
		},
	}
	svc, _ := newFixture(t, ts)

	body := bytes.NewReader([]byte("payload"))
	_, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID:        clientID,
		TenantID:        tenantID,
		Filename:        "bad.csv",
		Body:            body,
		PollUntilStored: true,
	})
	if err == nil {
		t.Fatal("expected error for BLOCKED")
	}
	if !errors.Is(err, connection.ErrFileRejected) {
		t.Errorf("expected ErrFileRejected, got %v", err)
	}
}

func TestUploadFile_PropagatesInitErrors(t *testing.T) {
	clientID, tenantID := uuid.New(), uuid.New()

	ts := &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_request","error_description":"unsupported file extension"}`)
		},
	}
	svc, _ := newFixture(t, ts)

	_, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: clientID,
		TenantID: tenantID,
		Filename: "weird.bin",
		Body:     bytes.NewReader([]byte("x")),
	})
	if err == nil {
		t.Fatal("expected init error")
	}
	if !errors.Is(err, connection.ErrInvalidRequest) {
		t.Errorf("expected ErrInvalidRequest, got %v", err)
	}
}

func TestUploadFile_PropagatesDataPUTErrors(t *testing.T) {
	clientID, tenantID := uuid.New(), uuid.New()

	ts := &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d37"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"error":"upload_state_conflict","error_description":"session already stored"}`)
		},
	}
	svc, _ := newFixture(t, ts)

	_, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: clientID,
		TenantID: tenantID,
		Filename: "dup.csv",
		Body:     bytes.NewReader([]byte("x")),
	})
	if err == nil {
		t.Fatal("expected 409 error")
	}
	if !errors.Is(err, connection.ErrUploadStateConflict) {
		t.Errorf("expected ErrUploadStateConflict, got %v", err)
	}
}

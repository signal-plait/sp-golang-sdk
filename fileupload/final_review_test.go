package fileupload_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/signal-plait/sp-golang-sdk/fileupload"
)

func TestUploadFile_AnEmptyFileGoesOutWithContentLengthZeroNotChunked_EveryAttempt(t *testing.T) {
	var mu sync.Mutex
	var lengths []int64
	var encodings [][]string
	svc, _ := newFixture(t, &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			lengths, encodings = append(lengths, r.ContentLength), append(encodings, r.TransferEncoding)
			n := len(lengths)
			mu.Unlock()
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable) // the SDK retries the PUT
				return
			}
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"error":"The file is empty.","code":"empty_file"}`)
		},
	})
	_, _ = svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "empty.csv", Body: bytes.NewReader(nil),
	})
	mu.Lock()
	defer mu.Unlock()
	if len(lengths) < 2 {
		t.Fatalf("attempts = %d, want the 503 and its retry", len(lengths))
	}
	for i := range lengths {
		if lengths[i] != 0 || len(encodings[i]) != 0 {
			t.Errorf("attempt %d: ContentLength = %d, TransferEncoding = %v; want 0 and none", i+1, lengths[i], encodings[i])
		}
	}
}

func TestUploadFile_TheUploadIDInThePathIsTheCanonicalForm(t *testing.T) {
	var dataPath, statusPath string
	svc, _ := newFixture(t, &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			// A form uuid.Parse accepts but a path should never carry.
			fmt.Fprint(w, `{"uploadId":"{3F2C9B41-7D5E-4A18-9C02-5B8E1F0A6D34}"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			dataPath = r.URL.Path
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"state":"RECEIVING","bytesReceived":1,"etag":"v2"}`)
		},
		uploadStat: func(w http.ResponseWriter, r *http.Request) {
			statusPath = r.URL.Path
			fmt.Fprint(w, storedStatusBody)
		},
	})
	_, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv", Body: bytes.NewReader([]byte("x")),
		PollUntilStored: true, PollInterval: 1,
	})
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	for _, p := range []string{dataPath, statusPath} {
		if !strings.Contains(p, "/uploads/3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34/") || strings.ContainsAny(p, "{}") {
			t.Errorf("path %q carries a non-canonical upload id", p)
		}
	}
}

// A 3xx the HTTP client does not follow (no Location) must never be read as the
// answer to a JSON call.
func TestEveryJSONCallRequiresA2xx(t *testing.T) {
	multiple := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMultipleChoices)
		fmt.Fprint(w, `{"state":"STORED","statuses":[]}`)
	}
	svc, _ := newFixture(t, &testServer{uploadInit: multiple, uploadStat: multiple, uploadData: multiple})

	if _, err := svc.GetUploadStatus(context.Background(), fileupload.GetUploadStatusRequest{UploadID: uuid.New()}); err == nil {
		t.Error("GetUploadStatus took a 300 for an answer")
	}
	if _, err := svc.GetUploadStatuses(context.Background(), fileupload.GetUploadStatusesRequest{UploadIDs: []uuid.UUID{uuid.New()}}); err == nil {
		t.Error("GetUploadStatuses took a 300 for an answer")
	}
	if _, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv", Body: bytes.NewReader([]byte("x")),
	}); err == nil {
		t.Error("UploadFile took a 300 from init for an answer")
	}
}

var _ io.Reader

// A first answer of ABORTED must end the poll as the later ones do, not
// loop on 304s until the timeout.
func TestUploadFile_APUTThatAnswersAbortedEndsThePollAtOnce(t *testing.T) {
	var polls int32
	svc, _ := newFixture(t, &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"state":"ABORTED","bytesReceived":1,"etag":"v4"}`)
		},
		uploadStat: func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&polls, 1)
			w.WriteHeader(http.StatusNotModified)
		},
	})
	start := time.Now()
	_, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv", Body: bytes.NewReader([]byte("x")),
		PollUntilStored: true, PollInterval: 5 * time.Millisecond, PollTimeout: 30 * time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "aborted") || atomic.LoadInt32(&polls) != 0 || time.Since(start) > 5*time.Second {
		t.Errorf("err %v, polls %d after %s; want an aborted error with no polling", err, polls, time.Since(start))
	}
}

func TestUploadFile_APUTAnsweredByARedirectIsAnErrorNotFollowed(t *testing.T) {
	var targetHits int32
	svc, ts := newFixture(t, &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/api/elsewhere/status", http.StatusFound) // a 302 would turn the PUT into a GET
		},
		uploadStat: func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&targetHits, 1)
			fmt.Fprint(w, storedStatusBody)
		},
	})
	_ = ts
	_, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv", Body: bytes.NewReader([]byte("x")),
	})
	if err == nil || atomic.LoadInt32(&targetHits) != 0 {
		t.Errorf("err %v, redirect target hits %d; the redirect must not be followed or read as the upload's answer", err, targetHits)
	}
}

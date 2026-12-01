package fileupload_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/signal-plait/sp-golang-sdk/connection"
	"github.com/signal-plait/sp-golang-sdk/fileupload"
)

// seekOnly hides ReadAt, so the SDK takes its rewind-and-reuse path.
type seekOnly struct{ r *bytes.Reader }

func (s seekOnly) Read(p []byte) (int, error)                { return s.r.Read(p) }
func (s seekOnly) Seek(off int64, whence int) (int64, error) { return s.r.Seek(off, whence) }

func TestUploadFile_ARetriedPUTSendsTheWholeBodyAgainUnderTheSameKey(t *testing.T) {
	payload := bytes.Repeat([]byte("date,spend\n2026-01-01,42\n"), 2000)
	bodies := map[string]func() io.ReadSeeker{
		"a ReaderAt body (an *os.File, a *bytes.Reader)": func() io.ReadSeeker { return bytes.NewReader(payload) },
		"a seek-only body": func() io.ReadSeeker { return seekOnly{bytes.NewReader(payload)} },
	}
	for name, mk := range bodies {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var keys []string
			var got [][]byte
			svc, _ := newFixture(t, &testServer{
				uploadInit: func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"}`)
				},
				uploadData: func(w http.ResponseWriter, r *http.Request) {
					b, _ := io.ReadAll(r.Body)
					mu.Lock()
					keys = append(keys, r.Header.Get("Idempotency-Key"))
					got = append(got, b)
					n := len(got)
					mu.Unlock()
					if n == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						fmt.Fprint(w, `{"error":"restarting","code":"service_restarting"}`)
						return
					}
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, `{"state":"STORED","bytesReceived":1,"etag":"v3"}`)
				},
			})
			resp, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
				ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv", Body: mk(),
			})
			if err != nil || resp.State != fileupload.StateStored {
				t.Fatalf("UploadFile = %+v, %v", resp, err)
			}
			if len(got) != 2 || !bytes.Equal(got[0], payload) || !bytes.Equal(got[1], payload) {
				t.Errorf("attempts sent %d bodies of sizes %v, want 2 full copies", len(got), sizes(got))
			}
			if keys[0] == "" || keys[0] != keys[1] {
				t.Errorf("Idempotency-Key = %v, want one key reused", keys)
			}
		})
	}
}

func sizes(bs [][]byte) []int {
	out := make([]int, len(bs))
	for i, b := range bs {
		out[i] = len(b)
	}
	return out
}

func TestUploadFile_AFailedPUTHandsBackTheUploadID(t *testing.T) {
	svc, _ := newFixture(t, &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"error":"x","code":"duplicate_upload"}`)
		},
	})
	resp, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv", Body: bytes.NewReader([]byte("x")),
	})
	if !errors.Is(err, connection.ErrDuplicateUpload) {
		t.Fatalf("err = %v", err)
	}
	if resp == nil || resp.UploadID.String() != "3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34" {
		t.Errorf("resp = %+v, want one carrying the upload id so GetUploadStatus can be asked", resp)
	}
}

func TestGetUploadStatus_AStalledAnswerIsBoundedWithoutACallerDeadline(t *testing.T) {
	defer fileupload.SetJSONCallTimeout(300 * time.Millisecond)()
	release := make(chan struct{})
	svc, ts := newFixture(t, &testServer{uploadStat: func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"state":`)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}})
	defer close(release)
	_ = ts

	start := time.Now()
	_, err := svc.GetUploadStatus(context.Background(), fileupload.GetUploadStatusRequest{UploadID: uuid.New()})
	if err == nil {
		t.Fatal("a stalled body must fail")
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %s; the call is not bounded", time.Since(start))
	}
}

func TestGetUploadStatus_ReadsAtMostThe32MBLimit(t *testing.T) {
	var big atomic.Int64
	svc, _ := newFixture(t, &testServer{uploadStat: func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"state":"STORED","pad":"`)
		chunk := bytes.Repeat([]byte("x"), 1<<20)
		for i := 0; i < 64; i++ {
			n, err := w.Write(chunk)
			big.Add(int64(n))
			if err != nil {
				return
			}
		}
		fmt.Fprint(w, `"}`)
	}})
	_, err := svc.GetUploadStatus(context.Background(), fileupload.GetUploadStatusRequest{UploadID: uuid.New()})
	if err == nil {
		t.Error("an answer past the limit must fail to decode")
	}
}

// A body that cannot be rewound fails the attempt: sending from the wrong offset would corrupt the file.
type seekFailsAfterRead struct {
	r    *bytes.Reader
	read atomic.Bool
}

func (s *seekFailsAfterRead) Read(p []byte) (int, error) { s.read.Store(true); return s.r.Read(p) }
func (s *seekFailsAfterRead) Seek(off int64, whence int) (int64, error) {
	if s.read.Load() {
		_, _ = s.r.Seek(500, io.SeekStart) // a seek that failed after moving: the position is now wrong
		return 0, errors.New("seek failed")
	}
	return s.r.Seek(off, whence)
}

func TestUploadFile_ABodyThatCannotBeRewoundFailsTheRetryInsteadOfSendingTheWrongBytes(t *testing.T) {
	var mu sync.Mutex
	var sent []int
	svc, _ := newFixture(t, &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			sent = append(sent, len(b))
			mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
		},
	})
	_, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv",
		Body: &seekFailsAfterRead{r: bytes.NewReader(bytes.Repeat([]byte("x"), 1000))},
	})
	if err == nil {
		t.Fatal("expected a failure")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) == 0 || sent[0] != 1000 {
		t.Fatalf("first attempt sent %v, want the whole 1000 bytes", sent)
	}
	for _, n := range sent[1:] {
		// The retry's request is aborted when its body fails to read; it delivers nothing.
		if n != 0 {
			t.Errorf("attempts sent %v: a body that cannot be rewound must not be sent again from the wrong offset", sent)
		}
	}
}

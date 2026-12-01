package fileupload_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/signal-plait/sp-golang-sdk/connection"
	"github.com/signal-plait/sp-golang-sdk/fileupload"
)

const storedStatusBody = `{
  "uploadId": "3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34",
  "state": "STORED", "terminal": true, "resumable": false,
  "bytesReceived": 184320, "etag": "v3",
  "expiresAt": "2026-08-31T18:36:34.838Z",
  "fileIds": ["b71e4c08-2a93-4f5d-8e10-6c2af9d31b57", "c82f5d19-3ba4-4a6e-9f21-7d3bf0e42c68"],
  "verdict": "clean"
}`

func TestGetUploadStatus_ReadsEveryField(t *testing.T) {
	clientID, tenantID := uuid.New(), uuid.New()
	uploadID := uuid.MustParse("3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34")
	var seenMethod, seenPath, seenIfNoneMatch string
	svc, _ := newFixture(t, &testServer{uploadStat: func(w http.ResponseWriter, r *http.Request) {
		seenMethod, seenPath, seenIfNoneMatch = r.Method, r.URL.Path, r.Header.Get("If-None-Match")
		fmt.Fprint(w, storedStatusBody)
	}})

	st, err := svc.GetUploadStatus(context.Background(), fileupload.GetUploadStatusRequest{
		ClientID: clientID, TenantID: tenantID, UploadID: uploadID,
	})
	if err != nil {
		t.Fatalf("GetUploadStatus: %v", err)
	}

	if seenMethod != http.MethodGet {
		t.Errorf("method = %s, want GET", seenMethod)
	}
	wantPath := fmt.Sprintf("/api/clients/%s/tenants/%s/uploads/%s/status", clientID, tenantID, uploadID)
	if seenPath != wantPath {
		t.Errorf("path = %s, want %s", seenPath, wantPath)
	}
	if seenIfNoneMatch != "" {
		t.Errorf("If-None-Match = %q, want none when IfNoneMatch is unset", seenIfNoneMatch)
	}
	if st.UploadID != uploadID || st.State != fileupload.StateStored || !st.Terminal || st.Resumable {
		t.Errorf("status = %+v", st)
	}
	if st.BytesReceived != 184320 || st.ETag != "v3" || st.Verdict != "clean" {
		t.Errorf("status = %+v", st)
	}
	if st.ExpiresAt == nil || !st.ExpiresAt.Equal(time.Date(2026, 8, 31, 18, 36, 34, 838000000, time.UTC)) {
		t.Errorf("ExpiresAt = %v", st.ExpiresAt)
	}
	if len(st.FileIDs) != 2 || st.FileIDs[1].String() != "c82f5d19-3ba4-4a6e-9f21-7d3bf0e42c68" {
		t.Errorf("FileIDs = %v", st.FileIDs)
	}
}

func TestGetUploadStatus_ReadsABlockedUploadsReason(t *testing.T) {
	svc, _ := newFixture(t, &testServer{uploadStat: func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34","state":"BLOCKED","terminal":true,"resumable":false,"bytesReceived":0,"etag":"v2","verdict":"blocked","reason":"Infected: Eicar-Test-Signature"}`)
	}})
	st, err := svc.GetUploadStatus(context.Background(), fileupload.GetUploadStatusRequest{UploadID: uuid.New()})
	if err != nil {
		t.Fatal(err)
	}
	if st.State != fileupload.StateBlocked || st.Verdict != "blocked" || st.Reason != "Infected: Eicar-Test-Signature" || len(st.FileIDs) != 0 {
		t.Errorf("status = %+v", st)
	}
}

func TestGetUploadStatus_AnUnchangedETagIsNotModified(t *testing.T) {
	var seenIfNoneMatch string
	svc, _ := newFixture(t, &testServer{uploadStat: func(w http.ResponseWriter, r *http.Request) {
		seenIfNoneMatch = r.Header.Get("If-None-Match")
		w.WriteHeader(http.StatusNotModified)
	}})

	st, err := svc.GetUploadStatus(context.Background(), fileupload.GetUploadStatusRequest{
		UploadID: uuid.New(), IfNoneMatch: `"v3"`,
	})
	if st != nil {
		t.Errorf("status = %+v, want nil on 304", st)
	}
	if seenIfNoneMatch != `"v3"` {
		t.Errorf("If-None-Match = %q", seenIfNoneMatch)
	}
	var apiErr *connection.APIError
	if !errors.Is(err, connection.ErrNotModified) || !errors.As(err, &apiErr) || apiErr.StatusCode != 304 {
		t.Errorf("err = %v, want an *APIError 304 satisfying ErrNotModified", err)
	}
}

func TestGetUploadStatus_ErrorsAreTyped(t *testing.T) {
	svc, _ := newFixture(t, &testServer{uploadStat: func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
		fmt.Fprint(w, `{"error":"Upload session has expired"}`)
	}})
	_, err := svc.GetUploadStatus(context.Background(), fileupload.GetUploadStatusRequest{UploadID: uuid.New()})
	if !errors.Is(err, connection.ErrUploadExpired) {
		t.Errorf("err = %v, want ErrUploadExpired (a 410 with a bare sentence)", err)
	}
}

func TestGetUploadStatuses_SendsTheIDsAndReadsStatusesAndUnknown(t *testing.T) {
	clientID, tenantID := uuid.New(), uuid.New()
	a, b, gone := uuid.New(), uuid.New(), uuid.New()
	var seenMethod, seenPath, seenContentType string
	var seenBody struct {
		UploadIDs []string `json:"uploadIds"`
	}
	svc, _ := newFixture(t, &testServer{uploadStat: func(w http.ResponseWriter, r *http.Request) {
		seenMethod, seenPath, seenContentType = r.Method, r.URL.Path, r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&seenBody)
		fmt.Fprintf(w, `{"statuses":[
		  {"uploadId":%q,"state":"STORED","terminal":true,"resumable":false,"bytesReceived":10,"etag":"v3","fileIds":["b71e4c08-2a93-4f5d-8e10-6c2af9d31b57"],"verdict":"clean"},
		  {"uploadId":%q,"state":"INIT","terminal":false,"resumable":true,"bytesReceived":0,"etag":"v1","expiresAt":"2026-08-31T19:02:11.400Z"}
		],"unknown":[%q]}`, a, b, gone)
	}})

	out, err := svc.GetUploadStatuses(context.Background(), fileupload.GetUploadStatusesRequest{
		ClientID: clientID, TenantID: tenantID, UploadIDs: []uuid.UUID{a, b, gone},
	})
	if err != nil {
		t.Fatalf("GetUploadStatuses: %v", err)
	}

	if seenMethod != http.MethodPost || seenPath != fmt.Sprintf("/api/clients/%s/tenants/%s/uploads/status", clientID, tenantID) {
		t.Errorf("request = %s %s", seenMethod, seenPath)
	}
	if seenContentType != "application/json" {
		t.Errorf("Content-Type = %q", seenContentType)
	}
	if len(seenBody.UploadIDs) != 3 || seenBody.UploadIDs[0] != a.String() || seenBody.UploadIDs[2] != gone.String() {
		t.Errorf("sent ids = %v", seenBody.UploadIDs)
	}
	if len(out.Statuses) != 2 || out.Statuses[0].UploadID != a || !out.Statuses[0].Terminal || len(out.Statuses[0].FileIDs) != 1 {
		t.Errorf("statuses = %+v", out.Statuses)
	}
	if got := out.Statuses[1]; !got.Resumable || got.Terminal || got.State != fileupload.StateInit || got.ExpiresAt == nil {
		t.Errorf("second status = %+v", got)
	}
	if len(out.Unknown) != 1 || out.Unknown[0] != gone.String() {
		t.Errorf("Unknown = %v", out.Unknown)
	}
}

func TestGetUploadStatuses_RefusesAnEmptyOrOversizedListBeforeSending(t *testing.T) {
	var calls int32
	svc, _ := newFixture(t, &testServer{uploadStat: func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		fmt.Fprint(w, `{"statuses":[]}`)
	}})

	if _, err := svc.GetUploadStatuses(context.Background(), fileupload.GetUploadStatusesRequest{}); err == nil {
		t.Error("an empty list must be refused")
	}

	ids := make([]uuid.UUID, fileupload.MaxBatchStatusIDs+1)
	for i := range ids {
		ids[i] = uuid.New()
	}
	if _, err := svc.GetUploadStatuses(context.Background(), fileupload.GetUploadStatusesRequest{UploadIDs: ids}); err == nil {
		t.Error("more than MaxBatchStatusIDs ids must be refused")
	}
	if _, err := svc.GetUploadStatuses(context.Background(), fileupload.GetUploadStatusesRequest{UploadIDs: ids[:fileupload.MaxBatchStatusIDs]}); err != nil {
		t.Errorf("exactly MaxBatchStatusIDs ids is allowed: %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("server calls = %d, want only the one valid request to reach it", got)
	}
}

func TestGetUploadStatuses_ServerRefusalIsTyped(t *testing.T) {
	svc, _ := newFixture(t, &testServer{uploadStat: func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"uploadIds must contain at most 100 ids"}`)
	}})
	_, err := svc.GetUploadStatuses(context.Background(), fileupload.GetUploadStatusesRequest{UploadIDs: []uuid.UUID{uuid.New()}})
	var apiErr *connection.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "invalid_request" || !strings.Contains(apiErr.Description, "at most 100") {
		t.Errorf("err = %v", err)
	}
}

func TestUploadFile_SendsAutoMergeOnlyWhenAsked(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name      string
		autoMerge *bool
		wantKey   bool
		wantValue bool
	}{
		{"unset leaves the field out", nil, false, false},
		{"false is sent", &no, true, false},
		{"true is sent", &yes, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var initBody map[string]any
			svc, _ := newFixture(t, &testServer{
				uploadInit: func(w http.ResponseWriter, r *http.Request) {
					_ = json.NewDecoder(r.Body).Decode(&initBody)
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34","maxRows":1000000}`)
				},
				uploadData: func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprint(w, `{"state":"STORED","bytesReceived":1,"etag":"v1"}`)
				},
			})
			_, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
				ClientID: uuid.New(), TenantID: uuid.New(), Filename: "trial.csv",
				Body: bytes.NewReader([]byte("x")), AutoMerge: c.autoMerge,
			})
			if err != nil {
				t.Fatalf("UploadFile: %v", err)
			}
			got, present := initBody["autoMerge"]
			if present != c.wantKey {
				t.Fatalf("autoMerge present = %v, want %v (body %v)", present, c.wantKey, initBody)
			}
			if present && got != c.wantValue {
				t.Errorf("autoMerge = %v, want %v", got, c.wantValue)
			}
			if initBody["filename"] != "trial.csv" || initBody["declaredSize"] != float64(1) {
				t.Errorf("init body lost its other fields: %v", initBody)
			}
		})
	}
}

func TestUploadFile_ReturnsTheUploadIDAndTheFileIDs(t *testing.T) {
	uploadID := "3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"
	svc, _ := newFixture(t, &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"uploadId":%q}`, uploadID)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"state":"STORED","bytesReceived":1,"etag":"v3","fileIds":["b71e4c08-2a93-4f5d-8e10-6c2af9d31b57"]}`)
		},
	})
	resp, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv", Body: bytes.NewReader([]byte("x")),
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.UploadID.String() != uploadID {
		t.Errorf("UploadID = %s, want %s", resp.UploadID, uploadID)
	}
	if len(resp.FileIDs) != 1 || resp.FileIDs[0].String() != "b71e4c08-2a93-4f5d-8e10-6c2af9d31b57" {
		t.Errorf("FileIDs = %v", resp.FileIDs)
	}
}

func TestUploadFile_RefusesAnInitAnswerWithoutAUsableUploadID(t *testing.T) {
	svc, _ := newFixture(t, &testServer{uploadInit: func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"uploadId":"not-a-uuid"}`)
	}})
	_, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv", Body: bytes.NewReader([]byte("x")),
	})
	if err == nil || !strings.Contains(err.Error(), "upload id") {
		t.Errorf("err = %v, want a refusal naming the upload id", err)
	}
}

// A PUT answered 202 means another request holding the same key is still
// transferring: the SDK must poll the status endpoint, send If-None-Match with
// the last etag, treat a 304 as "no change", and stop at STORED.
func TestUploadFile_PollsAnInFlightUploadThroughToStored(t *testing.T) {
	var polls int32
	var etags []string
	svc, _ := newFixture(t, &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34","state":"RECEIVING","terminal":false,"resumable":true,"bytesReceived":5,"etag":"v2"}`)
		},
		uploadStat: func(w http.ResponseWriter, r *http.Request) {
			etags = append(etags, r.Header.Get("If-None-Match"))
			switch atomic.AddInt32(&polls, 1) {
			case 1:
				w.WriteHeader(http.StatusNotModified)
			default:
				fmt.Fprint(w, storedStatusBody)
			}
		},
	})

	resp, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv", Body: bytes.NewReader([]byte("12345")),
		PollUntilStored: true, PollInterval: 5 * time.Millisecond, PollTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if resp.State != fileupload.StateStored || len(resp.FileIDs) != 2 || resp.ETag != "v3" {
		t.Errorf("resp = %+v", resp)
	}
	if got := atomic.LoadInt32(&polls); got != 2 {
		t.Errorf("polls = %d, want 2 (a 304, then STORED)", got)
	}
	if len(etags) != 2 || etags[0] != "v2" || etags[1] != "v2" {
		t.Errorf("If-None-Match sent = %v, want the PUT answer's etag v2 each time", etags)
	}
}

func TestUploadFile_PollStopsOnAnAbortedUpload(t *testing.T) {
	var polls int32
	svc, _ := newFixture(t, &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"state":"RECEIVING","bytesReceived":1,"etag":"v2"}`)
		},
		uploadStat: func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&polls, 1)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34","state":"ABORTED","terminal":true,"resumable":false,"bytesReceived":1,"etag":"v3"}`)
		},
	})
	start := time.Now()
	_, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv", Body: bytes.NewReader([]byte("x")),
		PollUntilStored: true, PollInterval: 5 * time.Millisecond, PollTimeout: 30 * time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "aborted") {
		t.Errorf("err = %v, want an aborted-upload error", err)
	}
	if got := atomic.LoadInt32(&polls); got != 1 || time.Since(start) > 5*time.Second {
		t.Errorf("polls = %d after %s; an ABORTED upload ends the poll at once", got, time.Since(start))
	}
}

func TestUploadFile_PollKeepsTheWorkbookOutcomesTheStatusEndpointDoesNotRepeat(t *testing.T) {
	svc, _ := newFixture(t, &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"state":"VALIDATING","bytesReceived":1,"etag":"v2","sourceFileName":"Q3.xlsx","storedSheets":2,"warnings":[{"code":"identical_content_different_name","message":"m"}]}`)
		},
		uploadStat: func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, storedStatusBody) },
	})
	resp, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "Q3.xlsx", Body: bytes.NewReader([]byte("x")),
		PollUntilStored: true, PollInterval: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.SourceFileName != "Q3.xlsx" || resp.StoredSheets != 2 || len(resp.Warnings) != 1 {
		t.Errorf("the PUT's workbook fields were dropped by the poll: %+v", resp)
	}
}

func TestUploadFile_CodedRefusalsMatchTheirSentinels(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		sentinel error
		code     string
	}{
		{
			name: "duplicate", status: 409,
			body:     `{"error":"A file named a.csv with these contents already exists.","code":"duplicate_upload","duplicate":{"fileId":"b71e4c08-2a93-4f5d-8e10-6c2af9d31b57","fileName":"a.csv","uploadedAt":"2026-11-02T09:30:00Z"}}`,
			sentinel: connection.ErrDuplicateUpload, code: fileupload.CodeDuplicateUpload,
		},
		{
			name: "already completed", status: 409,
			body:     `{"error":"This upload has already completed.","code":"upload_already_completed","fileIds":["b71e4c08-2a93-4f5d-8e10-6c2af9d31b57"]}`,
			sentinel: connection.ErrUploadAlreadyCompleted, code: fileupload.CodeUploadAlreadyCompleted,
		},
		{
			name: "blocked session", status: 409,
			body:     `{"error":"This upload was blocked.","code":"upload_blocked","reason":"Infected: Eicar-Test-Signature"}`,
			sentinel: connection.ErrUploadBlocked, code: fileupload.CodeUploadBlocked,
		},
		{
			name: "too many rows", status: 422,
			body:     `{"error":"This file has more than 1,000,000 data rows.","code":"too_many_rows"}`,
			sentinel: connection.ErrTooManyRows, code: fileupload.CodeTooManyRows,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc, _ := newFixture(t, &testServer{
				uploadInit: func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"}`)
				},
				uploadData: func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(c.status)
					fmt.Fprint(w, c.body)
				},
			})
			_, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
				ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv", Body: bytes.NewReader([]byte("x")),
			})
			var apiErr *connection.APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("err = %v, want *APIError", err)
			}
			if apiErr.Code != c.code || !errors.Is(err, c.sentinel) {
				t.Errorf("Code = %q, errors.Is = %v; want %q matching its sentinel", apiErr.Code, errors.Is(err, c.sentinel), c.code)
			}
			if !strings.Contains(apiErr.Description, " ") {
				t.Errorf("Description should be the server's sentence, got %q", apiErr.Description)
			}
		})
	}
}

func TestDuplicateOf(t *testing.T) {
	dup := &connection.APIError{StatusCode: 409, Code: fileupload.CodeDuplicateUpload, Body: `{"error":"x","code":"duplicate_upload","duplicate":{"fileId":"b71e4c08-2a93-4f5d-8e10-6c2af9d31b57","fileName":"a.csv","sourceFileName":"Q3.xlsx","uploadedAt":"2026-11-02T09:30:00Z"}}`}
	got, ok := fileupload.DuplicateOf(fmt.Errorf("wrapped: %w", dup))
	if !ok || got.FileID.String() != "b71e4c08-2a93-4f5d-8e10-6c2af9d31b57" || got.FileName != "a.csv" || got.SourceFileName != "Q3.xlsx" ||
		got.UploadedAt == nil || !got.UploadedAt.Equal(time.Date(2026, 11, 2, 9, 30, 0, 0, time.UTC)) {
		t.Errorf("DuplicateOf = %+v, %v", got, ok)
	}

	// Caught by the database, not the pre-check: a duplicate with no file named.
	raced := &connection.APIError{StatusCode: 409, Code: fileupload.CodeDuplicateUpload, Body: `{"error":"x","code":"duplicate_upload"}`}
	if _, ok := fileupload.DuplicateOf(raced); ok {
		t.Error("a duplicate that names no file must report false")
	}
	if _, ok := fileupload.DuplicateOf(&connection.APIError{StatusCode: 409, Code: "upload_blocked", Body: `{"duplicate":{"fileId":"b71e4c08-2a93-4f5d-8e10-6c2af9d31b57"}}`}); ok {
		t.Error("only the duplicate_upload code carries a duplicate")
	}
	if _, ok := fileupload.DuplicateOf(io.EOF); ok {
		t.Error("a non-API error carries no duplicate")
	}
	if _, ok := fileupload.DuplicateOf(nil); ok {
		t.Error("nil carries no duplicate")
	}
}

func TestUploadFile_PollStopsOnATerminalStateItDoesNotKnow(t *testing.T) {
	var polls int32
	svc, _ := newFixture(t, &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"state":"RECEIVING","bytesReceived":1,"etag":"v2"}`)
		},
		uploadStat: func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&polls, 1)
			// No uploadId in the body, and a state this SDK has no constant for.
			fmt.Fprint(w, `{"state":"EXPIRED","terminal":true,"resumable":false,"bytesReceived":1,"etag":"v3"}`)
		},
	})
	start := time.Now()
	resp, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv", Body: bytes.NewReader([]byte("x")),
		PollUntilStored: true, PollInterval: 5 * time.Millisecond, PollTimeout: 30 * time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "EXPIRED") {
		t.Errorf("err = %v, want one naming the state", err)
	}
	if atomic.LoadInt32(&polls) != 1 || time.Since(start) > 5*time.Second {
		t.Errorf("polls = %d after %s; a terminal state ends the poll", polls, time.Since(start))
	}
	if resp == nil || resp.UploadID.String() != "3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34" {
		t.Errorf("resp = %+v, want the upload id kept when the status body omits it", resp)
	}
}

func TestUploadFile_APolledBlockKeepsTheUploadID(t *testing.T) {
	svc, _ := newFixture(t, &testServer{
		uploadInit: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"uploadId":"3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34"}`)
		},
		uploadData: func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"state":"BLOCKED","bytesReceived":0,"verdict":"blocked","reason":"av"}`)
		},
	})
	resp, err := svc.UploadFile(context.Background(), fileupload.UploadFileRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), Filename: "a.csv", Body: bytes.NewReader([]byte("x")), PollUntilStored: true,
	})
	if !errors.Is(err, connection.ErrFileRejected) || resp == nil || resp.UploadID.String() != "3f2c9b41-7d5e-4a18-9c02-5b8e1f0a6d34" {
		t.Errorf("resp = %+v, err = %v; want ErrFileRejected with the upload id handed back", resp, err)
	}
}

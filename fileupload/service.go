package fileupload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/signal-plait/sp-golang-sdk/connection"
)

// Service is the file-upload capability of the SDK. UploadFile runs the
// whole flow (init, data PUT, optional status polling); GetUploadStatus and
// GetUploadStatuses read the state of uploads already started.
//
// Service is safe for concurrent use by any number of goroutines.
type Service interface {
	// UploadFile opens an upload session, streams the file body, and
	// (optionally) polls until the server confirms the file is STORED
	// or BLOCKED. Body must be an io.ReadSeeker so the SDK can size
	// it, compute the SHA-256 digest, and rewind for the wire write.
	// Content-Length and Content-Type are auto-detected (length from
	// the seeker; type from the filename extension) and can be
	// overridden via the request struct.
	//
	// When the session was opened but the upload then failed, the error is
	// returned with a non-nil response that carries only UploadID (or, after
	// a poll, the last state seen), so GetUploadStatus can say whether the
	// file landed. Check err first.
	UploadFile(ctx context.Context, req UploadFileRequest) (*UploadDataResponse, error)

	// GetUploadStatus returns the state of one upload session: whether it is
	// finished (Terminal), whether sending the bytes again would still help
	// (Resumable), and the files it produced (FileIDs). With IfNoneMatch set
	// and nothing changed it returns an *APIError satisfying
	// errors.Is(err, ErrNotModified).
	GetUploadStatus(ctx context.Context, req GetUploadStatusRequest) (*UploadStatus, error)

	// GetUploadStatuses answers for up to MaxBatchStatusIDs upload sessions
	// in one call, for a caller that keeps a queue of uploads across
	// restarts. Ids that do not resolve come back in Unknown rather than
	// failing the call.
	GetUploadStatuses(ctx context.Context, req GetUploadStatusesRequest) (*BatchUploadStatus, error)
}

// jsonCallTimeout bounds each non-streaming call (init, status), reading its
// answer included, so a server that sends headers and then stalls cannot hold
// the caller forever. A var, so a test can shorten it.
var jsonCallTimeout = 2 * time.Minute

// maxJSONResponseBytes bounds what a JSON answer is read up to.
const maxJSONResponseBytes = 32 << 20

// New builds a Service that issues requests against apiBase (typically
// "https://api.signalplait.com/file-upload/customer/v1") via conn.
func New(conn connection.Connection, apiBase string) Service {
	return &service{
		conn:    conn,
		apiBase: strings.TrimRight(apiBase, "/"),
	}
}

type service struct {
	conn    connection.Connection
	apiBase string
}

func (s *service) uploadsBase(clientID, tenantID uuid.UUID) string {
	return fmt.Sprintf("%s/clients/%s/tenants/%s/uploads",
		s.apiBase, clientID.String(), tenantID.String())
}

func (s *service) UploadFile(ctx context.Context, req UploadFileRequest) (*UploadDataResponse, error) {
	if req.Body == nil {
		return nil, errors.New("fileupload: Body is required")
	}
	if req.Filename == "" {
		return nil, errors.New("fileupload: Filename is required")
	}

	size, err := seekerSize(req.Body)
	if err != nil {
		return nil, fmt.Errorf("fileupload: probe body size: %w", err)
	}

	digest := ""
	if req.ComputeDigest {
		digest, err = sha256Digest(req.Body)
		if err != nil {
			return nil, fmt.Errorf("fileupload: compute digest: %w", err)
		}
	}
	if _, err := req.Body.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("fileupload: rewind body: %w", err)
	}

	declared := size
	init, err := s.initUpload(ctx, initUploadInput{
		clientID:     req.ClientID,
		tenantID:     req.TenantID,
		filename:     req.Filename,
		declaredSize: &declared,
		autoMerge:    req.AutoMerge,
	})
	if err != nil {
		return nil, err
	}
	uploadID, err := uuid.Parse(init.UploadID)
	if err != nil {
		return nil, fmt.Errorf("fileupload: init response carries a bad upload id: %w", err)
	}

	idempotency := req.IdempotencyKey
	if idempotency == "" {
		idempotency = uuid.NewString()
	}
	ct := req.ContentType
	if ct == "" {
		ct = contentTypeForFilename(req.Filename)
	}

	uploadResp, err := s.uploadData(ctx, uploadDataInput{
		clientID:       req.ClientID,
		tenantID:       req.TenantID,
		uploadID:       uploadID,
		idempotencyKey: idempotency,
		body:           req.Body,
		contentLength:  size,
		contentType:    ct,
		digest:         digest,
	})
	if err != nil {
		// The session exists: hand its id back with the error, so GetUploadStatus
		// can say whether the file landed.
		return &UploadDataResponse{UploadID: uploadID}, err
	}
	uploadResp.UploadID = uploadID

	if !req.PollUntilStored {
		return uploadResp, nil
	}

	pollTimeout := req.PollTimeout
	if pollTimeout <= 0 {
		pollTimeout = 5 * time.Minute
	}
	pollInterval := req.PollInterval
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}

	return s.pollUntilStored(ctx, pollRequest{
		clientID: req.ClientID,
		tenantID: req.TenantID,
		uploadID: uploadID,
		last:     uploadResp,
		timeout:  pollTimeout,
		interval: pollInterval,
	})
}

func (s *service) initUpload(ctx context.Context, in initUploadInput) (*initUploadResponse, error) {
	body := map[string]any{"filename": in.filename}
	if in.declaredSize != nil {
		body["declaredSize"] = *in.declaredSize
	}
	if in.autoMerge != nil {
		body["autoMerge"] = *in.autoMerge
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("fileupload: marshal init body: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, jsonCallTimeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		s.uploadsBase(in.clientID, in.tenantID)+"/init",
		bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.ContentLength = int64(len(payload))
	httpReq.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(payload)), nil
	}

	resp, err := s.conn.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if !isSuccess(resp.StatusCode) {
		return nil, connection.ParseAPIError(resp)
	}
	defer resp.Body.Close()
	var out initUploadResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONResponseBytes)).Decode(&out); err != nil {
		return nil, fmt.Errorf("fileupload: decode init response: %w", err)
	}
	return &out, nil
}

func (s *service) uploadData(ctx context.Context, in uploadDataInput) (*UploadDataResponse, error) {
	endpoint := fmt.Sprintf("%s/%s/data", s.uploadsBase(in.clientID, in.tenantID), in.uploadID.String())
	newBody := bodyFactory(in.body, in.contentLength)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, newBody())
	if err != nil {
		return nil, err
	}
	httpReq.ContentLength = in.contentLength
	httpReq.Header.Set("Idempotency-Key", in.idempotencyKey)
	httpReq.Header.Set("Accept", "application/json")
	if in.contentType != "" {
		httpReq.Header.Set("Content-Type", in.contentType)
	}
	if in.digest != "" {
		httpReq.Header.Set("Digest", in.digest)
	}
	httpReq.GetBody = func() (io.ReadCloser, error) {
		body := newBody()
		if body == http.NoBody {
			// Wrapped, it would no longer read as empty and the retry would go out chunked.
			return http.NoBody, nil
		}
		return io.NopCloser(body), nil
	}

	resp, err := s.conn.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if !isSuccess(resp.StatusCode) {
		return nil, connection.ParseAPIError(resp)
	}
	defer resp.Body.Close()
	var out UploadDataResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONResponseBytes)).Decode(&out); err != nil {
		return nil, fmt.Errorf("fileupload: decode upload response: %w", err)
	}
	return &out, nil
}

func (s *service) GetUploadStatus(ctx context.Context, req GetUploadStatusRequest) (*UploadStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, jsonCallTimeout)
	defer cancel()
	endpoint := fmt.Sprintf("%s/%s/status", s.uploadsBase(req.ClientID, req.TenantID), req.UploadID)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Accept", "application/json")
	if req.IfNoneMatch != "" {
		httpReq.Header.Set("If-None-Match", req.IfNoneMatch)
	}

	resp, err := s.conn.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotModified {
		resp.Body.Close()
		return nil, &connection.APIError{
			StatusCode: http.StatusNotModified,
			Code:       connection.ErrNotModified.Error(),
		}
	}
	if !isSuccess(resp.StatusCode) {
		return nil, connection.ParseAPIError(resp)
	}
	defer resp.Body.Close()
	var out UploadStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONResponseBytes)).Decode(&out); err != nil {
		return nil, fmt.Errorf("fileupload: decode status response: %w", err)
	}
	return &out, nil
}

func (s *service) GetUploadStatuses(ctx context.Context, req GetUploadStatusesRequest) (*BatchUploadStatus, error) {
	if len(req.UploadIDs) == 0 {
		return nil, errors.New("fileupload: UploadIDs must not be empty")
	}
	if len(req.UploadIDs) > MaxBatchStatusIDs {
		return nil, fmt.Errorf("fileupload: UploadIDs must hold at most %d ids, got %d", MaxBatchStatusIDs, len(req.UploadIDs))
	}
	ctx, cancel := context.WithTimeout(ctx, jsonCallTimeout)
	defer cancel()
	ids := make([]string, len(req.UploadIDs))
	for i, id := range req.UploadIDs {
		ids[i] = id.String()
	}
	payload, err := json.Marshal(map[string]any{"uploadIds": ids})
	if err != nil {
		return nil, fmt.Errorf("fileupload: marshal status request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		s.uploadsBase(req.ClientID, req.TenantID)+"/status", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.ContentLength = int64(len(payload))
	httpReq.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(payload)), nil
	}

	resp, err := s.conn.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if !isSuccess(resp.StatusCode) {
		return nil, connection.ParseAPIError(resp)
	}
	defer resp.Body.Close()
	var out BatchUploadStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONResponseBytes)).Decode(&out); err != nil {
		return nil, fmt.Errorf("fileupload: decode batch status response: %w", err)
	}
	return &out, nil
}

// pollRequest is the input to pollUntilStored.
type pollRequest struct {
	clientID, tenantID, uploadID uuid.UUID
	last                         *UploadDataResponse
	timeout, interval            time.Duration
}

func (s *service) pollUntilStored(ctx context.Context, req pollRequest) (*UploadDataResponse, error) {
	deadline := time.Now().Add(req.timeout)
	last := req.last
	etag := ""
	if last != nil {
		etag = last.ETag
		if last.State == StateStored {
			return last, nil
		}
		if last.State == StateBlocked {
			return last, blockedError(last)
		}
		if last.State == StateAborted {
			return last, fmt.Errorf("fileupload: upload %s was aborted", req.uploadID)
		}
	}

	for {
		if time.Now().After(deadline) {
			return last, fmt.Errorf("fileupload: poll timeout after %s; last state %q", req.timeout, stateOf(last))
		}

		t := time.NewTimer(req.interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return last, ctx.Err()
		case <-t.C:
		}

		status, err := s.GetUploadStatus(ctx, GetUploadStatusRequest{
			ClientID:    req.clientID,
			TenantID:    req.tenantID,
			UploadID:    req.uploadID,
			IfNoneMatch: etag,
		})
		if err != nil {
			if errors.Is(err, connection.ErrNotModified) {
				continue
			}
			return last, err
		}
		if status.UploadID == uuid.Nil {
			status.UploadID = req.uploadID
		}
		next := responseFromStatus(status, last)
		last = next
		etag = next.ETag

		switch next.State {
		case StateStored:
			return next, nil
		case StateBlocked:
			return next, blockedError(next)
		case StateAborted:
			return next, fmt.Errorf("fileupload: upload %s was aborted", req.uploadID)
		}
		if status.Terminal {
			// A terminal state this SDK does not know: stop rather than wait out the timeout.
			return next, fmt.Errorf("fileupload: upload %s ended in state %q without being stored", req.uploadID, next.State)
		}
	}
}

// responseFromStatus carries a polled status into the UploadDataResponse
// UploadFile returns. The status endpoint does not repeat what only the data
// PUT reported (sheets, warnings), so the earlier answer's are kept.
func responseFromStatus(status *UploadStatus, earlier *UploadDataResponse) *UploadDataResponse {
	out := &UploadDataResponse{
		UploadID:      status.UploadID,
		State:         status.State,
		BytesReceived: status.BytesReceived,
		ETag:          status.ETag,
		Verdict:       status.Verdict,
		Reason:        status.Reason,
		FileIDs:       status.FileIDs,
	}
	if earlier != nil {
		out.SourceFileName = earlier.SourceFileName
		out.Sheets = earlier.Sheets
		out.StoredSheets = earlier.StoredSheets
		out.SkippedSheets = earlier.SkippedSheets
		out.Warnings = earlier.Warnings
	}
	return out
}

// bodyFactory returns a function that yields a fresh reader over the body for
// each send attempt. A body that supports ReadAt (an *os.File, a *bytes.Reader)
// gets an independent section reader per attempt, so a retry never shares a read
// position with the transport still draining the previous attempt. Any other
// ReadSeeker is rewound and reused.
func bodyFactory(body io.Reader, size int64) func() io.Reader {
	if size == 0 {
		// A non-nil empty reader with ContentLength 0 goes out chunked; NoBody
		// goes out with Content-Length: 0.
		return func() io.Reader { return http.NoBody }
	}
	if ra, ok := body.(io.ReaderAt); ok {
		return func() io.Reader { return io.NewSectionReader(ra, 0, size) }
	}
	if seeker, ok := body.(io.ReadSeeker); ok {
		return func() io.Reader {
			if _, err := seeker.Seek(0, io.SeekStart); err != nil {
				return errReader{err}
			}
			return seeker
		}
	}
	return func() io.Reader { return body }
}

// errReader fails every read with err, so a body that cannot be rewound fails
// the attempt instead of sending from the wrong offset.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func blockedError(r *UploadDataResponse) error {
	desc := "upload rejected"
	if r != nil && r.Reason != "" {
		desc = r.Reason
	}
	return &connection.APIError{
		StatusCode:  http.StatusUnprocessableEntity,
		Code:        connection.ErrFileRejected.Error(),
		Description: desc,
	}
}

func stateOf(r *UploadDataResponse) string {
	if r == nil {
		return ""
	}
	return r.State
}

func seekerSize(s io.Seeker) (int64, error) {
	cur, err := s.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, err
	}
	end, err := s.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	if _, err := s.Seek(cur, io.SeekStart); err != nil {
		return 0, err
	}
	return end, nil
}

func sha256Digest(r io.ReadSeeker) (string, error) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return "SHA-256=" + base64.StdEncoding.EncodeToString(h.Sum(nil)), nil
}

func contentTypeForFilename(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".csv":
		return "text/csv"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	}
	return ""
}

// isSuccess reports a 2xx answer. Anything else, a 3xx the HTTP client did not
// follow included, is parsed as an error and never returned as the payload.
func isSuccess(status int) bool { return status >= 200 && status <= 299 }

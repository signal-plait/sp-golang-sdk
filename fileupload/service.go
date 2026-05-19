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

// Service is the file-upload capability of the SDK. The public surface
// is a single method; init, data PUT and status polling all happen
// inside UploadFile.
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
	UploadFile(ctx context.Context, req UploadFileRequest) (*UploadDataResponse, error)
}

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
	init, err := s.initUpload(ctx, req.ClientID, req.TenantID, req.Filename, &declared)
	if err != nil {
		return nil, err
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
		uploadID:       init.UploadID,
		idempotencyKey: idempotency,
		body:           req.Body,
		contentLength:  size,
		contentType:    ct,
		digest:         digest,
	})
	if err != nil {
		return nil, err
	}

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

	return s.pollUntilStored(ctx, req.ClientID, req.TenantID, init.UploadID, uploadResp, pollTimeout, pollInterval)
}

func (s *service) initUpload(ctx context.Context, clientID, tenantID uuid.UUID, filename string, declaredSize *int64) (*initUploadResponse, error) {
	body := map[string]any{"filename": filename}
	if declaredSize != nil {
		body["declaredSize"] = *declaredSize
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("fileupload: marshal init body: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		s.uploadsBase(clientID, tenantID)+"/init",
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
	if resp.StatusCode >= 400 {
		return nil, connection.ParseAPIError(resp)
	}
	defer resp.Body.Close()
	var out initUploadResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("fileupload: decode init response: %w", err)
	}
	return &out, nil
}

func (s *service) uploadData(ctx context.Context, in uploadDataInput) (*UploadDataResponse, error) {
	endpoint := fmt.Sprintf("%s/%s/data", s.uploadsBase(in.clientID, in.tenantID), in.uploadID)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, in.body)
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
	if seeker, ok := in.body.(io.ReadSeeker); ok {
		httpReq.GetBody = func() (io.ReadCloser, error) {
			if _, err := seeker.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
			return io.NopCloser(seeker), nil
		}
	}

	resp, err := s.conn.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, connection.ParseAPIError(resp)
	}
	defer resp.Body.Close()
	var out UploadDataResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("fileupload: decode upload response: %w", err)
	}
	return &out, nil
}

func (s *service) getUploadStatus(ctx context.Context, clientID, tenantID uuid.UUID, uploadID, ifNoneMatch string) (*UploadDataResponse, error) {
	endpoint := fmt.Sprintf("%s/%s/status", s.uploadsBase(clientID, tenantID), uploadID)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Accept", "application/json")
	if ifNoneMatch != "" {
		httpReq.Header.Set("If-None-Match", ifNoneMatch)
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
	if resp.StatusCode >= 400 {
		return nil, connection.ParseAPIError(resp)
	}
	defer resp.Body.Close()
	var out UploadDataResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("fileupload: decode status response: %w", err)
	}
	return &out, nil
}

func (s *service) pollUntilStored(ctx context.Context, clientID, tenantID uuid.UUID, uploadID string, last *UploadDataResponse, timeout, interval time.Duration) (*UploadDataResponse, error) {
	deadline := time.Now().Add(timeout)
	etag := ""
	if last != nil {
		etag = last.ETag
		if last.State == StateStored {
			return last, nil
		}
		if last.State == StateBlocked {
			return nil, blockedError(last)
		}
	}

	for {
		if time.Now().After(deadline) {
			return last, fmt.Errorf("fileupload: poll timeout after %s; last state %q", timeout, stateOf(last))
		}

		t := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return last, ctx.Err()
		case <-t.C:
		}

		next, err := s.getUploadStatus(ctx, clientID, tenantID, uploadID, etag)
		if err != nil {
			var apiErr *connection.APIError
			if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotModified {
				continue
			}
			return last, err
		}
		last = next
		etag = next.ETag

		switch next.State {
		case StateStored:
			return next, nil
		case StateBlocked:
			return next, blockedError(next)
		}
	}
}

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

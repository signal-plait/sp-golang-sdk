package wovenexport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/signal-plait/sp-golang-sdk/connection"
)

// Service is the woven-export capability of the SDK. It is safe for
// concurrent use by any number of goroutines.
type Service interface {
	// ListVersions returns the paginated list of versions for a woven.
	// Use this to discover the versionId / categorySlug values needed
	// by the per-version download methods.
	ListVersions(ctx context.Context, req ListVersionsRequest) (*ListVersionsResponse, error)

	ExportSingle(ctx context.Context, req ExportRequest, w io.Writer) (int64, error)
	OpenSingleExport(ctx context.Context, req ExportRequest) (io.ReadCloser, error)

	ExportMulti(ctx context.Context, req ExportRequest) (*MultiExportResult, error)

	DownloadVersion(ctx context.Context, req DownloadVersionRequest, w io.Writer) (int64, error)
	OpenVersion(ctx context.Context, req DownloadVersionRequest) (io.ReadCloser, error)

	DownloadVersionSnapshot(ctx context.Context, req DownloadVersionRequest, w io.Writer) (int64, error)
	OpenVersionSnapshot(ctx context.Context, req DownloadVersionRequest) (io.ReadCloser, error)

	DownloadVersionCategory(ctx context.Context, req DownloadVersionCategoryRequest, w io.Writer) (int64, error)
	OpenVersionCategory(ctx context.Context, req DownloadVersionCategoryRequest) (io.ReadCloser, error)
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

func (s *service) wovenBase(clientID, tenantID, wovenID uuid.UUID) string {
	return fmt.Sprintf("%s/clients/%s/tenants/%s/wovens/%s",
		s.apiBase, clientID.String(), tenantID.String(), wovenID.String())
}

// --- List ---

func (s *service) ListVersions(ctx context.Context, req ListVersionsRequest) (*ListVersionsResponse, error) {
	endpoint := s.wovenBase(req.ClientID, req.TenantID, req.WovenID) + "/versions"
	q := url.Values{}
	if req.Page > 0 {
		q.Set("page", strconv.Itoa(req.Page))
	}
	if req.PageSize > 0 {
		q.Set("pageSize", strconv.Itoa(req.PageSize))
	}
	if req.Search != "" {
		q.Set("search", req.Search)
	}
	if len(q) > 0 {
		endpoint += "?" + q.Encode()
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Accept", "application/json")

	resp, err := s.conn.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, connection.ParseAPIError(resp)
	}
	defer resp.Body.Close()

	var out ListVersionsResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("wovenexport: decode list response: %w", err)
	}
	return &out, nil
}

// --- Export ---

func (s *service) ExportSingle(ctx context.Context, req ExportRequest, w io.Writer) (int64, error) {
	body, err := s.OpenSingleExport(ctx, req)
	if err != nil {
		return 0, err
	}
	defer body.Close()
	return io.Copy(w, body)
}

func (s *service) OpenSingleExport(ctx context.Context, req ExportRequest) (io.ReadCloser, error) {
	endpoint := s.wovenBase(req.ClientID, req.TenantID, req.WovenID) + "/data/export"
	q := url.Values{}
	mode := req.Mode
	if mode == "" {
		mode = ModeSingle
	}
	q.Set("mode", string(mode))
	if req.Format != "" {
		q.Set("format", string(req.Format))
	}
	if req.VersionName != "" {
		q.Set("versionName", req.VersionName)
	}
	endpoint += "?" + q.Encode()

	resp, err := s.openStream(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	if mode != ModeSingle {
		// Caller asked for single-export semantics but a different mode.
		// We don't second-guess the server response shape; surface it.
		_ = resp.Close()
		return nil, errors.New("wovenexport: OpenSingleExport called with non-single Mode; use ExportMulti")
	}
	return resp, nil
}

func (s *service) ExportMulti(ctx context.Context, req ExportRequest) (*MultiExportResult, error) {
	endpoint := s.wovenBase(req.ClientID, req.TenantID, req.WovenID) + "/data/export"
	q := url.Values{}
	q.Set("mode", string(ModeMulti))
	if req.Format != "" {
		q.Set("format", string(req.Format))
	}
	if req.VersionName != "" {
		q.Set("versionName", req.VersionName)
	}
	endpoint += "?" + q.Encode()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Accept", "application/json")

	resp, err := s.conn.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, connection.ParseAPIError(resp)
	}
	defer resp.Body.Close()

	var out MultiExportResult
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("wovenexport: decode multi response: %w", err)
	}
	return &out, nil
}

// --- Version downloads ---

func (s *service) DownloadVersion(ctx context.Context, req DownloadVersionRequest, w io.Writer) (int64, error) {
	return s.streamTo(ctx, s.versionPath(req, "/download"), w)
}

func (s *service) OpenVersion(ctx context.Context, req DownloadVersionRequest) (io.ReadCloser, error) {
	return s.openStream(ctx, s.versionPath(req, "/download"))
}

func (s *service) DownloadVersionSnapshot(ctx context.Context, req DownloadVersionRequest, w io.Writer) (int64, error) {
	return s.streamTo(ctx, s.versionPath(req, "/snapshot/download"), w)
}

func (s *service) OpenVersionSnapshot(ctx context.Context, req DownloadVersionRequest) (io.ReadCloser, error) {
	return s.openStream(ctx, s.versionPath(req, "/snapshot/download"))
}

func (s *service) DownloadVersionCategory(ctx context.Context, req DownloadVersionCategoryRequest, w io.Writer) (int64, error) {
	if req.CategorySlug == "" {
		return 0, errors.New("wovenexport: CategorySlug is required")
	}
	return s.streamTo(ctx, s.versionCategoryPath(req), w)
}

func (s *service) OpenVersionCategory(ctx context.Context, req DownloadVersionCategoryRequest) (io.ReadCloser, error) {
	if req.CategorySlug == "" {
		return nil, errors.New("wovenexport: CategorySlug is required")
	}
	return s.openStream(ctx, s.versionCategoryPath(req))
}

func (s *service) versionPath(req DownloadVersionRequest, suffix string) string {
	return fmt.Sprintf("%s/versions/%d%s",
		s.wovenBase(req.ClientID, req.TenantID, req.WovenID),
		req.VersionID, suffix)
}

func (s *service) versionCategoryPath(req DownloadVersionCategoryRequest) string {
	return fmt.Sprintf("%s/versions/%d/categories/%s/download",
		s.wovenBase(req.ClientID, req.TenantID, req.WovenID),
		req.VersionID, url.PathEscape(req.CategorySlug))
}

// --- shared stream helpers ---

func (s *service) openStream(ctx context.Context, endpoint string) (io.ReadCloser, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Accept", "text/csv, application/octet-stream, */*")

	resp, err := s.conn.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, connection.ParseAPIError(resp)
	}
	return resp.Body, nil
}

func (s *service) streamTo(ctx context.Context, endpoint string, w io.Writer) (int64, error) {
	body, err := s.openStream(ctx, endpoint)
	if err != nil {
		return 0, err
	}
	defer body.Close()
	return io.Copy(w, body)
}

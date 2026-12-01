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
	"time"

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

// jsonCallTimeout bounds each non-streaming call (the version list), reading its
// answer included, so a server that sends headers and then stalls cannot hold
// the caller forever. multiExportTimeout is longer: a multi export builds and
// stores one file per top category before it answers (the server's own write
// limit is 5 minutes). Downloads are streams, bounded by the caller's context.
var (
	jsonCallTimeout    = 2 * time.Minute
	multiExportTimeout = 6 * time.Minute
)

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

func (s *service) wovenBase(clientID, tenantID, wovenID uuid.UUID) string {
	return fmt.Sprintf("%s/clients/%s/tenants/%s/wovens/%s",
		s.apiBase, clientID.String(), tenantID.String(), wovenID.String())
}

// --- List ---

func (s *service) ListVersions(ctx context.Context, req ListVersionsRequest) (*ListVersionsResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, jsonCallTimeout)
	defer cancel()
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
	if !isSuccess(resp.StatusCode) {
		return nil, connection.ParseAPIError(resp)
	}
	defer resp.Body.Close()

	var out ListVersionsResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONResponseBytes)).Decode(&out); err != nil {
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
	mode := req.Mode
	if mode == "" {
		mode = ModeSingle
	}
	if mode != ModeSingle {
		// Refused before the request: a multi export saves a version on the
		// server, and its JSON answer is not a stream to read.
		return nil, errors.New("wovenexport: OpenSingleExport called with non-single Mode; use ExportMulti")
	}
	endpoint := s.wovenBase(req.ClientID, req.TenantID, req.WovenID) + "/data/export"
	q := url.Values{}
	q.Set("mode", string(mode))
	if req.Format != "" {
		q.Set("format", string(req.Format))
	}
	if req.VersionName != "" {
		q.Set("versionName", req.VersionName)
	}
	endpoint += "?" + q.Encode()

	// A single export saves a version too, once its stream completes, and the
	// route takes no idempotency key: retry it only where the server cannot
	// have acted, on its own connection, and never through a redirect.
	return s.openStream(ctx, endpoint, true)
}

func (s *service) ExportMulti(ctx context.Context, req ExportRequest) (*MultiExportResult, error) {
	ctx, cancel := context.WithTimeout(ctx, multiExportTimeout)
	defer cancel()
	// A multi export saves a version, and the route takes no idempotency key:
	// retry it only where the server cannot have acted (429, 503, a refused
	// connection), never after a 5xx other than 503 or a lost connection.
	ctx = connection.WithSafeRetriesOnly(ctx)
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
	// A fresh connection for this request: net/http itself replays a GET that
	// fails on a reused connection, which would send a saving request twice.
	httpReq.Close = true

	resp, err := s.conn.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if !isSuccess(resp.StatusCode) {
		return nil, connection.ParseAPIError(resp)
	}
	defer resp.Body.Close()

	var out MultiExportResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONResponseBytes)).Decode(&out); err != nil {
		return nil, fmt.Errorf("wovenexport: decode multi response: %w", err)
	}
	return &out, nil
}

// --- Version downloads ---

func (s *service) DownloadVersion(ctx context.Context, req DownloadVersionRequest, w io.Writer) (int64, error) {
	return s.streamTo(ctx, s.versionPath(req, "/download"), w)
}

func (s *service) OpenVersion(ctx context.Context, req DownloadVersionRequest) (io.ReadCloser, error) {
	return s.openStream(ctx, s.versionPath(req, "/download"), false)
}

func (s *service) DownloadVersionSnapshot(ctx context.Context, req DownloadVersionRequest, w io.Writer) (int64, error) {
	return s.streamTo(ctx, s.versionPath(req, "/snapshot/download"), w)
}

func (s *service) OpenVersionSnapshot(ctx context.Context, req DownloadVersionRequest) (io.ReadCloser, error) {
	return s.openStream(ctx, s.versionPath(req, "/snapshot/download"), false)
}

func (s *service) DownloadVersionCategory(ctx context.Context, req DownloadVersionCategoryRequest, w io.Writer) (int64, error) {
	if err := checkCategorySlug(req.CategorySlug); err != nil {
		return 0, err
	}
	return s.streamTo(ctx, s.versionCategoryPath(req), w)
}

func (s *service) OpenVersionCategory(ctx context.Context, req DownloadVersionCategoryRequest) (io.ReadCloser, error) {
	if err := checkCategorySlug(req.CategorySlug); err != nil {
		return nil, err
	}
	return s.openStream(ctx, s.versionCategoryPath(req), false)
}

// checkCategorySlug refuses an empty slug and the two path segments that would
// climb out of the category route once escaped.
func checkCategorySlug(slug string) error {
	switch slug {
	case "":
		return errors.New("wovenexport: CategorySlug is required")
	case ".", "..":
		return fmt.Errorf("wovenexport: CategorySlug %q is not a category", slug)
	}
	return nil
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

// openStream opens a GET and returns its body. savesVersion marks a request the
// server acts on (an export saves a woven version): see connection.WithSafeRetriesOnly.
func (s *service) openStream(ctx context.Context, endpoint string, savesVersion bool) (io.ReadCloser, error) {
	if savesVersion {
		ctx = connection.WithSafeRetriesOnly(ctx)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Accept", "text/csv, application/octet-stream, */*")
	if savesVersion {
		httpReq.Close = true // net/http replays a GET silently on a reused connection
	}

	resp, err := s.conn.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if !isSuccess(resp.StatusCode) {
		return nil, connection.ParseAPIError(resp)
	}
	return resp.Body, nil
}

func (s *service) streamTo(ctx context.Context, endpoint string, w io.Writer) (int64, error) {
	body, err := s.openStream(ctx, endpoint, false)
	if err != nil {
		return 0, err
	}
	defer body.Close()
	return io.Copy(w, body)
}

// isSuccess reports a 2xx answer. Anything else, a 3xx the HTTP client did not
// follow included, is parsed as an error and never returned as the payload.
func isSuccess(status int) bool { return status >= 200 && status <= 299 }

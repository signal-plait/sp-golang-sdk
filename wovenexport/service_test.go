package wovenexport_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/signal-plait/sp-golang-sdk/connection"
	"github.com/signal-plait/sp-golang-sdk/wovenexport"
)

func newSvc(t *testing.T, dataHandler http.HandlerFunc) (wovenexport.Service, *httptest.Server) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"jwt","token_type":"Bearer","expires_in":60}`)
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		dataHandler(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	conn, err := connection.New(connection.Config{
		ClientID:     "spc_test",
		ClientSecret: "sp_secret_test",
		AuthBase:     srv.URL,
	})
	if err != nil {
		t.Fatalf("connection.New: %v", err)
	}
	return wovenexport.New(conn, srv.URL+"/api"), srv
}

func TestExportSingle_StreamsCSVToWriter(t *testing.T) {
	clientID, tenantID, wovenID := uuid.New(), uuid.New(), uuid.New()
	payload := strings.Repeat("date,spend\n2026-01-01,42\n", 100)

	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("mode") != "single" {
			t.Errorf("expected mode=single, got %q", r.URL.Query().Get("mode"))
		}
		w.Header().Set("Content-Type", "text/csv")
		fmt.Fprint(w, payload)
	})

	var buf bytes.Buffer
	n, err := svc.ExportSingle(context.Background(), wovenexport.ExportRequest{
		ClientID: clientID, TenantID: tenantID, WovenID: wovenID,
	}, &buf)
	if err != nil {
		t.Fatalf("ExportSingle: %v", err)
	}
	if int(n) != len(payload) {
		t.Errorf("expected %d bytes, got %d", len(payload), n)
	}
	if buf.String() != payload {
		t.Errorf("body mismatch")
	}
}

func TestOpenSingleExport_ReturnsReadableStream(t *testing.T) {
	clientID, tenantID, wovenID := uuid.New(), uuid.New(), uuid.New()
	payload := "date,spend\n2026-01-01,42\n"

	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		fmt.Fprint(w, payload)
	})

	rc, err := svc.OpenSingleExport(context.Background(), wovenexport.ExportRequest{
		ClientID: clientID, TenantID: tenantID, WovenID: wovenID,
	})
	if err != nil {
		t.Fatalf("OpenSingleExport: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != payload {
		t.Errorf("body mismatch")
	}
}

func TestExportMulti_DecodesJSONIndex(t *testing.T) {
	clientID, tenantID, wovenID := uuid.New(), uuid.New(), uuid.New()

	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("mode") != "multi" {
			t.Errorf("expected mode=multi, got %q", r.URL.Query().Get("mode"))
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{
            "wovenVersionId": 7,
            "versionNumber": 2,
            "wovenId": "%s",
            "mode": "multi",
            "format": "hybrid",
            "files": [
              {"topCategoryId":1,"topCategorySlug":"media","s3Key":"k1","fileSize":100,"metricColumns":["spend"],"downloadUrl":"/d/1"}
            ]
        }`, wovenID.String())
	})

	res, err := svc.ExportMulti(context.Background(), wovenexport.ExportRequest{
		ClientID: clientID, TenantID: tenantID, WovenID: wovenID,
	})
	if err != nil {
		t.Fatalf("ExportMulti: %v", err)
	}
	if res.WovenVersionID != 7 {
		t.Errorf("expected version 7, got %d", res.WovenVersionID)
	}
	if len(res.Files) != 1 || res.Files[0].TopCategorySlug != "media" {
		t.Errorf("unexpected files: %+v", res.Files)
	}
}

func TestDownloadVersionCategory_URLEncodesSlug(t *testing.T) {
	clientID, tenantID, wovenID := uuid.New(), uuid.New(), uuid.New()
	var capturedPath string

	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.EscapedPath()
		w.Header().Set("Content-Type", "text/csv")
		fmt.Fprint(w, "x,y\n")
	})

	var buf bytes.Buffer
	_, err := svc.DownloadVersionCategory(context.Background(), wovenexport.DownloadVersionCategoryRequest{
		ClientID: clientID, TenantID: tenantID, WovenID: wovenID,
		VersionID:    3,
		CategorySlug: "media/paid search",
	}, &buf)
	if err != nil {
		t.Fatalf("DownloadVersionCategory: %v", err)
	}
	if !strings.Contains(capturedPath, "media%2Fpaid%20search") {
		t.Errorf("expected slug to be URL-encoded in path, got %q", capturedPath)
	}
}

func TestListVersions_HappyPath_SingleAndMultiMode(t *testing.T) {
	clientID, tenantID, wovenID := uuid.New(), uuid.New(), uuid.New()

	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/versions") {
			t.Errorf("expected /versions path, got %q", r.URL.Path)
		}
		if r.URL.RawQuery != "" {
			t.Errorf("expected no query params when using defaults, got %q", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
            "versions": [
              {
                "versionId": 7, "versionNumber": 3,
                "exportFormat": "hybrid", "exportMode": "single",
                "exportedAt": "2026-05-19T10:00:00Z", "exportedByEmail": "etl@acme.io",
                "minDate": "2026-01-01T00:00:00Z", "maxDate": "2026-04-30T00:00:00Z",
                "spanDays": 120, "rowCount": 12000
              },
              {
                "versionId": 8, "versionNumber": 4,
                "exportFormat": "hybrid", "exportMode": "multi",
                "exportedAt": "2026-05-19T11:00:00Z", "exportedByEmail": "etl@acme.io",
                "minDate": "2026-01-01T00:00:00Z", "maxDate": "2026-04-30T00:00:00Z",
                "spanDays": 120, "rowCount": 12000,
                "categories": ["media", "sales"]
              }
            ],
            "total": 2, "page": 1, "pageSize": 25
        }`)
	})

	resp, err := svc.ListVersions(context.Background(), wovenexport.ListVersionsRequest{
		ClientID: clientID, TenantID: tenantID, WovenID: wovenID,
	})
	if err != nil {
		t.Fatalf("ListVersions: %v", err)
	}
	if resp.Total != 2 {
		t.Errorf("expected Total=2, got %d", resp.Total)
	}
	if len(resp.Versions) != 2 {
		t.Fatalf("expected 2 versions, got %d", len(resp.Versions))
	}
	if resp.Versions[0].ExportMode != "single" || len(resp.Versions[0].Categories) != 0 {
		t.Errorf("single-mode version should have empty Categories; got %+v", resp.Versions[0].Categories)
	}
	if resp.Versions[1].ExportMode != "multi" {
		t.Errorf("expected second version mode=multi, got %q", resp.Versions[1].ExportMode)
	}
	if got := resp.Versions[1].Categories; len(got) != 2 || got[0] != "media" || got[1] != "sales" {
		t.Errorf("multi-mode Categories mismatch: %+v", got)
	}
}

func TestListVersions_SendsPaginationAndSearchQuery(t *testing.T) {
	clientID, tenantID, wovenID := uuid.New(), uuid.New(), uuid.New()
	var capturedQuery string

	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		capturedQuery = r.URL.Query().Encode()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"versions":[],"total":0,"page":2,"pageSize":10}`)
	})

	_, err := svc.ListVersions(context.Background(), wovenexport.ListVersionsRequest{
		ClientID: clientID, TenantID: tenantID, WovenID: wovenID,
		Page: 2, PageSize: 10, Search: "Q1 Final",
	})
	if err != nil {
		t.Fatalf("ListVersions: %v", err)
	}
	for _, want := range []string{"page=2", "pageSize=10", "search=Q1+Final"} {
		if !strings.Contains(capturedQuery, want) {
			t.Errorf("expected query to contain %q, got %q", want, capturedQuery)
		}
	}
}

func TestListVersions_404MapsToNotFound(t *testing.T) {
	clientID, tenantID, wovenID := uuid.New(), uuid.New(), uuid.New()

	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":"not_found","error_description":"woven not found"}`)
	})

	_, err := svc.ListVersions(context.Background(), wovenexport.ListVersionsRequest{
		ClientID: clientID, TenantID: tenantID, WovenID: wovenID,
	})
	if err == nil {
		t.Fatal("expected 404 error")
	}
	if !errors.Is(err, connection.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

func TestDownloadVersion_403MapsToForbidden(t *testing.T) {
	clientID, tenantID, wovenID := uuid.New(), uuid.New(), uuid.New()

	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		fmt.Fprint(w, `{"error":"forbidden","error_description":"woven outside scope"}`)
	})

	var buf bytes.Buffer
	_, err := svc.DownloadVersion(context.Background(), wovenexport.DownloadVersionRequest{
		ClientID: clientID, TenantID: tenantID, WovenID: wovenID, VersionID: 1,
	}, &buf)
	if err == nil {
		t.Fatal("expected 403 error")
	}
	if !errors.Is(err, connection.ErrForbidden) {
		t.Errorf("expected ErrForbidden, got %v", err)
	}
}

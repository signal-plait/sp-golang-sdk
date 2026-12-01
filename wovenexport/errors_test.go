package wovenexport_test

import (
	"bytes"
	"context"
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
	"github.com/signal-plait/sp-golang-sdk/wovenexport"
)

func TestOpenSingleExport_RefusesAMultiModeBeforeSendingAnything(t *testing.T) {
	var hits int32
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
	})
	_, err := svc.OpenSingleExport(context.Background(), wovenexport.ExportRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New(), Mode: wovenexport.ModeMulti,
	})
	if err == nil || !strings.Contains(err.Error(), "ExportMulti") {
		t.Errorf("err = %v, want a refusal that names ExportMulti", err)
	}
	// A multi export saves a version on the server: asking and then discarding
	// the answer would leave one behind.
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Errorf("server hits = %d, want 0", got)
	}
}

func TestDownloadVersion_ARestartingServiceIsRetriedThroughItsCodedRefusal(t *testing.T) {
	var hits int32
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"error":"The service is restarting; send the request again.","code":"service_restarting"}`)
			return
		}
		fmt.Fprint(w, "date,spend\n")
	})
	var buf bytes.Buffer
	_, err := svc.DownloadVersion(context.Background(), wovenexport.DownloadVersionRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New(), VersionID: 7,
	}, &buf)
	if err != nil || buf.String() != "date,spend\n" || atomic.LoadInt32(&hits) != 2 {
		t.Errorf("err = %v, body %q, hits %d; want the retried download to succeed", err, buf.String(), hits)
	}
}

func TestExportSingle_AnExhaustedRestartCarriesItsCodeAndWait(t *testing.T) {
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":"The service is restarting; send the request again.","code":"service_restarting"}`)
	})
	var buf bytes.Buffer
	_, err := svc.ExportSingle(context.Background(), wovenexport.ExportRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New(),
	}, &buf)
	var apiErr *connection.APIError
	if !errors.As(err, &apiErr) || !errors.Is(err, connection.ErrServiceRestarting) {
		t.Fatalf("err = %v, want an *APIError satisfying ErrServiceRestarting", err)
	}
	if apiErr.RetryAfter.Hours() != 1 || apiErr.Description == "" {
		t.Errorf("RetryAfter = %s, Description = %q; the caller needs the wait and the sentence", apiErr.RetryAfter, apiErr.Description)
	}
}

func TestExportMulti_ValidationRefusalCarriesTheServersSentence(t *testing.T) {
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"validation: woven has no metric columns to export"}`)
	})
	_, err := svc.ExportMulti(context.Background(), wovenexport.ExportRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New(),
	})
	var apiErr *connection.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v", err)
	}
	if apiErr.Code != "invalid_request" || !strings.Contains(apiErr.Description, "no metric columns") {
		t.Errorf("Code = %q, Description = %q", apiErr.Code, apiErr.Description)
	}
}

func TestListVersions_AMissingFeatureFlagIsForbidden(t *testing.T) {
	// The customer routes sit behind a client feature flag; a client without it
	// gets a bare 403 sentence, never a code.
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error":"feature disabled for client"}`)
	})
	_, err := svc.ListVersions(context.Background(), wovenexport.ListVersionsRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New(),
	})
	if !errors.Is(err, connection.ErrForbidden) {
		t.Errorf("err = %v, want ErrForbidden", err)
	}
}

func TestListVersions_AMissingScopeIsInsufficientScope(t *testing.T) {
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error":"insufficient_scope","required_scope":"customer:woven-export"}`)
	})
	_, err := svc.ListVersions(context.Background(), wovenexport.ListVersionsRequest{
		ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New(),
	})
	if !errors.Is(err, connection.ErrInsufficientScope) {
		t.Errorf("err = %v, want ErrInsufficientScope", err)
	}
}

func TestDownloadVersionCategory_RefusesSlugsThatClimbOutOfTheRoute(t *testing.T) {
	var hits int32
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) { atomic.AddInt32(&hits, 1) })
	for _, slug := range []string{"", ".", ".."} {
		req := wovenexport.DownloadVersionCategoryRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New(), VersionID: 1, CategorySlug: slug}
		if _, err := svc.OpenVersionCategory(context.Background(), req); err == nil {
			t.Errorf("OpenVersionCategory(%q) should be refused", slug)
		}
		if _, err := svc.DownloadVersionCategory(context.Background(), req, io.Discard); err == nil {
			t.Errorf("DownloadVersionCategory(%q) should be refused", slug)
		}
	}
	if atomic.LoadInt32(&hits) != 0 {
		t.Error("a refused slug must send nothing")
	}
	// A real slug still goes out, escaped.
	var path string
	svc2, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) { path = r.URL.EscapedPath(); fmt.Fprint(w, "x") })
	if _, err := svc2.DownloadVersionCategory(context.Background(),
		wovenexport.DownloadVersionCategoryRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New(), VersionID: 1, CategorySlug: "paid media"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(path, "/categories/paid%20media/download") {
		t.Errorf("path = %s", path)
	}
}

func TestListVersions_AStalledAnswerIsBoundedWithoutACallerDeadline(t *testing.T) {
	defer wovenexport.SetJSONCallTimeout(300 * time.Millisecond)()
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"versions":[`)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	})
	start := time.Now()
	_, err := svc.ListVersions(context.Background(), wovenexport.ListVersionsRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New()})
	if err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("err = %v after %s; want a bounded failure", err, time.Since(start))
	}
}

func TestDownloadsAndListsRequireA2xx(t *testing.T) {
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMultipleChoices)
		fmt.Fprint(w, "<html>choose one</html>")
	})
	var buf bytes.Buffer
	if _, err := svc.DownloadVersion(context.Background(), wovenexport.DownloadVersionRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New(), VersionID: 1}, &buf); err == nil || buf.Len() != 0 {
		t.Errorf("a 300 was written out as the CSV: err %v, %d bytes", err, buf.Len())
	}
	if _, err := svc.ListVersions(context.Background(), wovenexport.ListVersionsRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New()}); err == nil {
		t.Error("ListVersions took a 300 for an answer")
	}
	if _, err := svc.ExportMulti(context.Background(), wovenexport.ExportRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New()}); err == nil {
		t.Error("ExportMulti took a 300 for an answer")
	}
}

// ExportMulti saves a version and takes no idempotency key: it must not be sent
// twice after the server may have acted.
func TestExportMulti_IsNotRetriedAfterTheServerMayHaveActed(t *testing.T) {
	for _, status := range []int{500, 502, 504} {
		var hits int32
		svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&hits, 1)
			w.WriteHeader(status)
			fmt.Fprint(w, `{"error":"bad gateway"}`)
		})
		_, err := svc.ExportMulti(context.Background(), wovenexport.ExportRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New()})
		if err == nil || atomic.LoadInt32(&hits) != 1 {
			t.Errorf("status %d: err %v after %d hits, want one hit and an error", status, err, hits)
		}
	}
}

func TestExportMulti_IsRetriedOnA503ThatSavedNothing(t *testing.T) {
	var hits int32
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"error":"restarting","code":"service_restarting"}`)
			return
		}
		fmt.Fprint(w, `{"wovenVersionId":9,"versionNumber":3,"files":[]}`)
	})
	out, err := svc.ExportMulti(context.Background(), wovenexport.ExportRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New()})
	if err != nil || out.WovenVersionID != 9 || atomic.LoadInt32(&hits) != 2 {
		t.Errorf("out %+v, err %v, hits %d; want the retried export to succeed", out, err, hits)
	}
}

func TestListVersions_IsStillRetriedOnA502(t *testing.T) {
	var hits int32
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"versions":[],"total":0,"page":1,"pageSize":25}`)
	})
	if _, err := svc.ListVersions(context.Background(), wovenexport.ListVersionsRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New()}); err != nil || atomic.LoadInt32(&hits) != 2 {
		t.Errorf("err %v after %d hits; a read-only call keeps its retries", err, hits)
	}
}

func TestExportMulti_UsesAFreshConnectionAndIsNotRedirected(t *testing.T) {
	var closed bool
	var targetHits int32
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/target") {
			atomic.AddInt32(&targetHits, 1)
			return
		}
		closed = r.Close
		http.Redirect(w, r, "/api/target", http.StatusFound)
	})
	_, err := svc.ExportMulti(context.Background(), wovenexport.ExportRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New()})
	if !closed {
		t.Error("ExportMulti must ask for Connection: close, so net/http cannot replay it on a reused connection")
	}
	if err == nil || atomic.LoadInt32(&targetHits) != 0 {
		t.Errorf("err %v, redirect target hits %d; a saving request is never followed through a redirect", err, targetHits)
	}
}

// The single export saves a version once its stream completes, and the route
// takes no idempotency key, so it is held to the same rule as ExportMulti.
func TestExportSingle_IsNotRetriedAfterTheServerMayHaveActed(t *testing.T) {
	for _, status := range []int{500, 502, 504} {
		var hits int32
		svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&hits, 1)
			w.WriteHeader(status)
			fmt.Fprint(w, `{"error":"bad gateway"}`)
		})
		var buf bytes.Buffer
		_, err := svc.ExportSingle(context.Background(), wovenexport.ExportRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New()}, &buf)
		if err == nil || atomic.LoadInt32(&hits) != 1 {
			t.Errorf("status %d: err %v after %d hits, want one hit and an error", status, err, hits)
		}
	}
}

func TestExportSingle_IsRetriedOnA503AndUsesAFreshConnectionAndNoRedirect(t *testing.T) {
	var hits, targetHits int32
	var closed bool
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/target") {
			atomic.AddInt32(&targetHits, 1)
			return
		}
		closed = r.Close
		if atomic.AddInt32(&hits, 1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"error":"restarting","code":"service_restarting"}`)
			return
		}
		fmt.Fprint(w, "date,spend\n")
	})
	var buf bytes.Buffer
	if _, err := svc.ExportSingle(context.Background(), wovenexport.ExportRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New()}, &buf); err != nil || buf.String() != "date,spend\n" || atomic.LoadInt32(&hits) != 2 {
		t.Errorf("err %v, body %q, hits %d; want the 503 retried to success", err, buf.String(), hits)
	}
	if !closed {
		t.Error("the single export must ask for Connection: close")
	}

	svc2, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/target") {
			atomic.AddInt32(&targetHits, 1)
			return
		}
		http.Redirect(w, r, "/api/target", http.StatusFound)
	})
	if _, err := svc2.ExportSingle(context.Background(), wovenexport.ExportRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New()}, &buf); err == nil || atomic.LoadInt32(&targetHits) != 0 {
		t.Errorf("err %v, redirect target hits %d; a saving export is never followed through a redirect", err, targetHits)
	}
}

// Downloads of a saved version read only: they keep their retries.
func TestDownloadVersion_IsStillRetriedOnA502(t *testing.T) {
	var hits int32
	svc, _ := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, "x")
	})
	if _, err := svc.DownloadVersion(context.Background(), wovenexport.DownloadVersionRequest{ClientID: uuid.New(), TenantID: uuid.New(), WovenID: uuid.New(), VersionID: 1}, io.Discard); err != nil || atomic.LoadInt32(&hits) != 2 {
		t.Errorf("err %v after %d hits", err, hits)
	}
}

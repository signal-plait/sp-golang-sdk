package wovenexport

import (
	"time"

	"github.com/google/uuid"
)

// ListVersionsRequest is the input to Service.ListVersions.
//
// Page defaults to 1 server-side; PageSize defaults to 25 (max 100).
// Search optionally filters by name or version number.
type ListVersionsRequest struct {
	ClientID uuid.UUID
	TenantID uuid.UUID
	WovenID  uuid.UUID
	Page     int
	PageSize int
	Search   string
}

// WovenVersionSummary is one row in ListVersionsResponse.Versions.
// It carries the customer-relevant fields of a woven version - enough
// to pick a version and dispatch the right per-version download call -
// without leaking the server's internal blobs (plait / column / anomaly
// / processing-rules snapshots, storage locations, etc.).
type WovenVersionSummary struct {
	VersionID            uint      `json:"versionId"`
	VersionNumber        int       `json:"versionNumber"`
	Name                 *string   `json:"name,omitempty"`
	ExportFormat         string    `json:"exportFormat"`
	ExportMode           string    `json:"exportMode"`
	ExportedAt           time.Time `json:"exportedAt"`
	ExportedByEmail      string    `json:"exportedByEmail,omitempty"`
	MinDate              time.Time `json:"minDate"`
	MaxDate              time.Time `json:"maxDate"`
	SpanDays             int       `json:"spanDays"`
	RowCount             int64     `json:"rowCount"`
	ExportFileSize       *int64    `json:"exportFileSize,omitempty"`
	DataSnapshotFileSize *int64    `json:"dataSnapshotFileSize,omitempty"`
	DataQualityScore     *float64  `json:"dataQualityScore,omitempty"`
	ModelQualityScore    *float64  `json:"modelQualityScore,omitempty"`
	// Categories lists the top-category slugs available on this version
	// for the per-category download endpoint. Populated only for
	// multi-mode versions; nil for single-mode.
	Categories []string `json:"categories,omitempty"`
}

// ListVersionsResponse is the paginated wrapper returned by ListVersions.
type ListVersionsResponse struct {
	Versions []WovenVersionSummary `json:"versions"`
	Total    int64                 `json:"total"`
	Page     int                   `json:"page"`
	PageSize int                   `json:"pageSize"`
}

// ExportMode selects the on-demand export shape.
//   - ModeSingle: one CSV file streamed over the wire.
//   - ModeMulti: a JSON index of per-top-category CSVs held for download,
//     each fetchable via DownloadVersionCategory.
type ExportMode string

const (
	ModeSingle ExportMode = "single"
	ModeMulti  ExportMode = "multi"
)

// ExportFormat selects the column layout of the exported CSV.
//   - FormatHybrid (default): metric columns retain top-category prefixes.
//   - FormatWide: every metric column is fully expanded.
type ExportFormat string

const (
	FormatHybrid ExportFormat = "hybrid"
	FormatWide   ExportFormat = "wide"
)

// ExportRequest is the input to ExportSingle / OpenSingleExport / ExportMulti.
//
// Mode and Format default to ModeSingle and FormatHybrid when empty.
// VersionName, when non-empty, labels the WovenVersion record created
// as a side-effect of the export. Maximum 255 characters.
type ExportRequest struct {
	ClientID    uuid.UUID
	TenantID    uuid.UUID
	WovenID     uuid.UUID
	Mode        ExportMode
	Format      ExportFormat
	VersionName string
}

// MultiExportResult is the JSON body returned for mode=multi exports.
// Each entry in Files describes a per-top-category CSV held for download.
// Use DownloadVersionCategory (with VersionNumber/WovenVersionID and
// TopCategorySlug) to fetch each one.
type MultiExportResult struct {
	WovenVersionID uint                  `json:"wovenVersionId"`
	VersionNumber  int                   `json:"versionNumber"`
	WovenID        uuid.UUID             `json:"wovenId"`
	Mode           ExportMode            `json:"mode"`
	Format         ExportFormat          `json:"format"`
	Files          []MultiExportCategory `json:"files"`
}

// MultiExportCategory is one row in MultiExportResult.Files.
type MultiExportCategory struct {
	TopCategoryID   uint   `json:"topCategoryId"`
	TopCategorySlug string `json:"topCategorySlug"`
	// S3Key is an internal locator kept for compatibility with v0.1.0. Do not
	// rely on it; fetch the file with DownloadVersionCategory.
	S3Key         string   `json:"s3Key"`
	FileSize      int64    `json:"fileSize"`
	MetricColumns []string `json:"metricColumns"`
	DownloadURL   string   `json:"downloadUrl"`
}

// DownloadVersionRequest is the input to DownloadVersion / OpenVersion
// and the snapshot variants.
type DownloadVersionRequest struct {
	ClientID  uuid.UUID
	TenantID  uuid.UUID
	WovenID   uuid.UUID
	VersionID uint
}

// DownloadVersionCategoryRequest is the input to DownloadVersionCategory /
// OpenVersionCategory. CategorySlug is URL-encoded by the SDK.
type DownloadVersionCategoryRequest struct {
	ClientID     uuid.UUID
	TenantID     uuid.UUID
	WovenID      uuid.UUID
	VersionID    uint
	CategorySlug string
}

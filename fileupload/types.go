package fileupload

import (
	"io"
	"time"

	"github.com/google/uuid"
)

// Upload state values returned by the server in the JSON response body
// of UploadFile.
const (
	StateInit       = "INIT"
	StateReceiving  = "RECEIVING"
	StateValidating = "VALIDATING"
	StateStored     = "STORED"
	StateBlocked    = "BLOCKED"
	StateAborted    = "ABORTED"
)

// MaxBatchStatusIDs is the most upload ids one GetUploadStatuses call may ask
// about.
const MaxBatchStatusIDs = 100

// UploadFileRequest is the input to Service.UploadFile.
//
// Body must be an io.ReadSeeker so the SDK can probe the file size,
// compute a SHA-256 digest, and rewind for the wire write. Content-
// Length is derived from the seeker; Content-Type is derived from the
// filename extension and can be overridden via ContentType.
type UploadFileRequest struct {
	ClientID uuid.UUID
	TenantID uuid.UUID
	Filename string
	Body     io.ReadSeeker

	// ContentType overrides the auto-detected type. Optional.
	ContentType string

	// IdempotencyKey overrides the auto-generated UUID v4. Optional.
	// Reuse a key on retry to make the server short-circuit duplicates.
	IdempotencyKey string

	// AutoMerge, when set to false, asks the platform to process the file
	// but leave merging it into its strands to you: the file still inherits
	// the classification of a structurally identical earlier file, only the
	// merge is skipped. Nil (the default) and true leave auto-merge on. The
	// choice covers every sheet of a workbook and lasts for the file.
	AutoMerge *bool

	// ComputeDigest, when true, makes the SDK compute SHA-256 of the
	// body in a separate pass and send it as the Digest header for
	// server-side integrity verification.
	ComputeDigest bool

	// PollUntilStored, when true, makes UploadFile loop on the upload
	// status endpoint until the server reports STORED (success) or
	// BLOCKED (file rejected; returned as *APIError{Code:
	// "file_rejected"}). When false, UploadFile returns immediately
	// after the data PUT.
	PollUntilStored bool

	// PollTimeout caps the overall wait when PollUntilStored is true.
	// Defaults to 5 minutes if zero or negative.
	PollTimeout time.Duration

	// PollInterval is the wait between status checks. Defaults to
	// 2 seconds if zero or negative.
	PollInterval time.Duration
}

// UploadDataResponse is the JSON body returned by the upload PUT and
// the status GET. The State field is one of StateInit, StateReceiving,
// StateValidating, StateStored, StateBlocked or StateAborted.
type UploadDataResponse struct {
	// UploadID names the upload session. The SDK fills it in on every
	// UploadFile result, so a caller whose poll timed out can ask
	// GetUploadStatus about it later.
	UploadID      uuid.UUID `json:"uploadId"`
	State         string    `json:"state"`
	BytesReceived int64     `json:"bytesReceived"`
	ETag          string    `json:"etag"`
	Verdict       string    `json:"verdict,omitempty"`
	Reason        string    `json:"reason,omitempty"`

	// SourceFileName and Sheets are populated only when the upload was an
	// .xlsx workbook, which is stored as one file per sheet.
	SourceFileName string         `json:"sourceFileName,omitempty"`
	Sheets         []SheetOutcome `json:"sheets,omitempty"`
	StoredSheets   int            `json:"storedSheets,omitempty"`
	SkippedSheets  int            `json:"skippedSheets,omitempty"`

	// Warnings are non-blocking notices about an upload that SUCCEEDED —
	// today, that its contents match a file already held under a different
	// name. See WarningIdenticalContentDifferentName.
	Warnings []UploadWarning `json:"warnings,omitempty"`

	// FileIDs are the files this upload produced, in the order they were stored.
	// Plural because one upload is not one file: a workbook is stored as one
	// file per sheet, so a caller must not assume a single id here.
	FileIDs []uuid.UUID `json:"fileIds,omitempty"`
}

// SheetOutcome reports what happened to one tab of an uploaded workbook.
//
// A sheet that could not be stored is skipped rather than failing the whole
// workbook, so Status is "stored" or "skipped". A skipped sheet has no file
// at all: it carries Code and Reason instead of FileID.
type SheetOutcome struct {
	SheetName  string   `json:"sheetName"`
	SheetIndex int      `json:"sheetIndex"`
	Status     string   `json:"status"`
	FileID     string   `json:"fileId,omitempty"`
	FileName   string   `json:"fileName,omitempty"`
	Rows       int      `json:"rows,omitempty"`
	Columns    int      `json:"columns,omitempty"`
	Code       string   `json:"code,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
}

// UploadWarning is a non-blocking notice about a successful upload.
type UploadWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// FileID identifies the pre-existing file the warning refers to.
	FileID string `json:"fileId,omitempty"`
}

// Sheet outcome statuses.
const (
	SheetStatusStored  = "stored"
	SheetStatusSkipped = "skipped"
)

// CodeDuplicateUpload is the *APIError Code returned (with HTTP 409) when the
// tenant already holds a file with BOTH the same uploaded filename and the same
// contents. Uploading the same contents under a DIFFERENT name succeeds, and
// reports WarningIdenticalContentDifferentName instead.
const CodeDuplicateUpload = "duplicate_upload"

// WarningIdenticalContentDifferentName is the Warnings code raised when an
// upload's contents match a file already held under a different name.
const WarningIdenticalContentDifferentName = "identical_content_different_name"

// Upload refusal codes, matched on *APIError.Code (or with errors.Is against
// the sentinels of the same name in the signalplait package).
const (
	// CodeUploadAlreadyCompleted is returned with HTTP 409 when an upload
	// session that already stored its file is sent again under a different
	// Idempotency-Key. The file landed: read the APIError body's "fileIds".
	CodeUploadAlreadyCompleted = "upload_already_completed"

	// CodeUploadBlocked is returned with HTTP 409 when the session was
	// blocked (an antivirus verdict, a policy refusal). Start a new upload.
	CodeUploadBlocked = "upload_blocked"

	// CodeTooManyRows is returned with HTTP 422 when the file holds more data
	// rows than one file may (1,000,000, per sheet for a workbook). The
	// description says how to split it.
	CodeTooManyRows = "too_many_rows"
)

// UploadStatus is the server's answer about one upload session: the body of
// GetUploadStatus and each entry of GetUploadStatuses.
type UploadStatus struct {
	UploadID uuid.UUID `json:"uploadId"`
	// State is one of the State* constants.
	State string `json:"state"`
	// Terminal is true once the upload will not change again: STORED,
	// BLOCKED or ABORTED.
	Terminal bool `json:"terminal"`
	// Resumable is true only while the session is open (INIT or RECEIVING)
	// and unexpired. It is the one flag that means sending the bytes again
	// is still meaningful. Terminal and Resumable are not complements: an
	// expired INIT session is neither.
	Resumable     bool       `json:"resumable"`
	BytesReceived int64      `json:"bytesReceived"`
	ETag          string     `json:"etag"`
	ExpiresAt     *time.Time `json:"expiresAt,omitempty"`

	// FileIDs are the files the upload produced; set once STORED. A workbook
	// has one per stored sheet.
	FileIDs []uuid.UUID `json:"fileIds,omitempty"`

	// Verdict is "clean" when STORED and "blocked" when BLOCKED. Reason says
	// why a BLOCKED upload was refused, in words safe to show a user.
	Verdict string `json:"verdict,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// GetUploadStatusRequest is the input to Service.GetUploadStatus.
type GetUploadStatusRequest struct {
	ClientID uuid.UUID
	TenantID uuid.UUID
	UploadID uuid.UUID

	// IfNoneMatch is an ETag from an earlier status ("v3"). When the status
	// has not changed since, the call returns an *APIError with
	// StatusCode 304 that satisfies errors.Is(err, ErrNotModified).
	IfNoneMatch string
}

// GetUploadStatusesRequest is the input to Service.GetUploadStatuses.
type GetUploadStatusesRequest struct {
	ClientID uuid.UUID
	TenantID uuid.UUID

	// UploadIDs are the sessions to ask about: 1 to MaxBatchStatusIDs of
	// them. Duplicates are answered once.
	UploadIDs []uuid.UUID
}

// BatchUploadStatus is the answer to GetUploadStatuses.
type BatchUploadStatus struct {
	// Statuses holds the sessions the caller may see, in the order asked.
	Statuses []UploadStatus `json:"statuses"`

	// Unknown are the ids that do not resolve for this caller: expired and
	// swept, never existed, or another client's. The server does not say
	// which. An unknown id is never a reason to send the bytes again; start a
	// new upload if the file is still wanted.
	Unknown []string `json:"unknown,omitempty"`
}

// DuplicateFile identifies the file a rejected duplicate upload matched.
type DuplicateFile struct {
	FileID         uuid.UUID  `json:"fileId"`
	FileName       string     `json:"fileName"`
	SourceFileName string     `json:"sourceFileName,omitempty"`
	UploadedAt     *time.Time `json:"uploadedAt,omitempty"`
}

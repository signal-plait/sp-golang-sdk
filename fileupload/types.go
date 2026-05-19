package fileupload

import (
	"io"
	"time"

	"github.com/google/uuid"
)

// Upload state values returned by the server in the JSON response body
// of UploadFile.
const (
	StateInit      = "INIT"
	StateReceiving = "RECEIVING"
	StateStored    = "STORED"
	StateBlocked   = "BLOCKED"
)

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
// StateStored, or StateBlocked.
type UploadDataResponse struct {
	State         string `json:"state"`
	BytesReceived int64  `json:"bytesReceived"`
	ETag          string `json:"etag"`
	Verdict       string `json:"verdict,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

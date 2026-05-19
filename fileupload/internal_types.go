package fileupload

import (
	"io"

	"github.com/google/uuid"
)

// initUploadResponse mirrors the JSON body of POST /uploads/init.
// Internal; the customer never sees the upload ID directly.
type initUploadResponse struct {
	UploadID        string   `json:"uploadId"`
	AllowedTypes    []string `json:"allowedTypes"`
	MaxSizeBytes    int64    `json:"maxSizeBytes"`
	StatusURL       string   `json:"statusUrl"`
	RequiredHeaders []string `json:"requiredHeaders"`
	Accepts         []string `json:"accepts"`
}

// uploadDataInput is the internal call signature for the data PUT.
// The exported UploadFileRequest carries the caller-facing fields;
// uploadDataInput is what the inner helper takes after auto-detection.
type uploadDataInput struct {
	clientID       uuid.UUID
	tenantID       uuid.UUID
	uploadID       string
	idempotencyKey string
	body           io.Reader
	contentLength  int64
	contentType    string
	digest         string
}

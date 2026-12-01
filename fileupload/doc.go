// Package fileupload wraps the Signal Plait customer file-upload API.
//
// [Service.UploadFile] opens the upload session, streams the file body,
// optionally computes a SHA-256 digest for integrity verification, and
// (optionally) polls the server until the file is STORED or BLOCKED.
// Content-Length and Content-Type are auto-detected from the body and
// filename; both can be overridden via the request struct.
//
// [Service.GetUploadStatus] and [Service.GetUploadStatuses] read the state
// of uploads already started, for a program that queues uploads across
// restarts. Refusals are *connection.APIError values; see [DuplicateOf].
package fileupload

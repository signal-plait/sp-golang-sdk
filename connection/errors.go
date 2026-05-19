package connection

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// APIError carries everything the SDK could decode from an unsuccessful
// API response. Its Code field matches the JSON "error" field returned
// by the server (or an SDK-chosen code for cases the server did not
// classify itself).
type APIError struct {
	StatusCode  int
	Code        string
	Description string
	Body        string
	RequestID   string
}

func (e *APIError) Error() string {
	if e.Description != "" {
		return fmt.Sprintf("signalplait: %s (%d): %s", e.Code, e.StatusCode, e.Description)
	}
	return fmt.Sprintf("signalplait: %s (%d)", e.Code, e.StatusCode)
}

// Is matches against the Code-rooted sentinels. An APIError with Code
// "invalid_client" satisfies errors.Is(err, ErrInvalidClient).
func (e *APIError) Is(target error) bool {
	if target == nil {
		return false
	}
	return e.Code == target.Error()
}

var (
	ErrInvalidRequest      = errors.New("invalid_request")
	ErrInvalidClient       = errors.New("invalid_client")
	ErrInvalidScope        = errors.New("invalid_scope")
	ErrUnsupportedGrant    = errors.New("unsupported_grant_type")
	ErrUnauthorizedClient  = errors.New("unauthorized_client")
	ErrInsufficientScope   = errors.New("insufficient_scope")
	ErrInvalidToken        = errors.New("invalid_token")
	ErrRateLimited         = errors.New("rate_limited")
	ErrUploadStateConflict = errors.New("upload_state_conflict")
	ErrUploadExpired       = errors.New("upload_session_expired")
	ErrPayloadTooLarge     = errors.New("payload_too_large")
	ErrFileRejected        = errors.New("file_rejected")
	ErrNotFound            = errors.New("not_found")
	ErrNotModified         = errors.New("not_modified")
	ErrForbidden           = errors.New("forbidden")
	ErrServerError         = errors.New("server_error")
)

// ParseAPIError reads an error body off resp and returns a typed *APIError.
// The response body is consumed. Callers should not Close resp.Body
// afterwards; ParseAPIError does so.
func ParseAPIError(resp *http.Response) *APIError {
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))

	var payload struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &payload)

	code := payload.Error
	if code == "" {
		code = codeForStatus(resp.StatusCode)
	}

	return &APIError{
		StatusCode:  resp.StatusCode,
		Code:        code,
		Description: payload.ErrorDescription,
		Body:        string(body),
		RequestID:   resp.Header.Get("X-Request-Id"),
	}
}

func codeForStatus(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return ErrInvalidToken.Error()
	case http.StatusForbidden:
		return ErrForbidden.Error()
	case http.StatusNotFound:
		return ErrNotFound.Error()
	case http.StatusConflict:
		return ErrUploadStateConflict.Error()
	case http.StatusGone:
		return ErrUploadExpired.Error()
	case http.StatusRequestEntityTooLarge:
		return ErrPayloadTooLarge.Error()
	case http.StatusUnprocessableEntity:
		return ErrFileRejected.Error()
	case http.StatusTooManyRequests:
		return ErrRateLimited.Error()
	case http.StatusNotModified:
		return ErrNotModified.Error()
	default:
		if status >= 500 {
			return ErrServerError.Error()
		}
		return ErrInvalidRequest.Error()
	}
}

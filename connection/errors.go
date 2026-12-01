package connection

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"
	"unicode"
	"unicode/utf8"
)

// maxErrorBodyBytes bounds what ParseAPIError reads off an error response, and
// maxStoredBodyBytes what it keeps on APIError.Body.
const (
	maxErrorBodyBytes  = 64 * 1024
	maxStoredBodyBytes = 8 * 1024
)

// APIError carries everything the SDK could decode from an unsuccessful
// API response.
//
// The server answers in two shapes, and the SDK reads both:
//
//   - OAuth errors (the token endpoint, RFC 6749): {"error": "<code>",
//     "error_description": "<sentence>"}.
//   - API errors: {"error": "<sentence>", "code": "<code>"}, and for a guided
//     refusal also "because" and "suggestedFixes".
//
// Code is the machine value to branch on in either shape; Description is the
// sentence that is safe to show a user.
type APIError struct {
	StatusCode int

	// Code is the server's machine-readable code ("invalid_client",
	// "duplicate_upload", "too_many_rows", ...). When the response carries no
	// code the SDK derives one from the HTTP status, so Code is never empty.
	Code string

	// Description is the server's human-readable sentence.
	Description string

	// Because explains why a request was refused, when the server says. It
	// accompanies SuggestedFixes on a guided refusal.
	Because string

	// SuggestedFixes are the one-decision ways out the server offers for a
	// guided refusal, in the order to offer them.
	SuggestedFixes []SuggestedFix

	// RetryAfter is the server's Retry-After, zero when it sent none. A 429 or
	// 503 the SDK did not retry (its wait was longer than
	// RetryConfig.MaxRetryAfter, or the attempts ran out) tells the caller here
	// how long to wait before trying again.
	RetryAfter time.Duration

	// ExpiredAt is when the client's subscription ended, set on a
	// "subscription_expired" refusal.
	ExpiredAt *time.Time

	// Body is the raw response body, truncated to 8 KB, exactly as the server
	// sent it: it is untrusted text, so do not print it unescaped to a terminal
	// or a log. Fields the SDK does not model (a duplicate upload's "duplicate",
	// an upload's "fileIds") are read from it with Decode. Every other text field
	// of an APIError is cleaned and bounded.
	Body string

	// rawBody is the body as far as it was read (up to 64 KB), for Decode.
	rawBody string

	RequestID string
}

// SuggestedFix is one way out of a guided refusal. Code, Label and Description
// are cleaned and bounded like the rest of an APIError's text. The server's
// shape is open-ended, so Raw holds the whole JSON object as sent, untrusted,
// for the fields not modelled here (the request to send, a body patch).
type SuggestedFix struct {
	Code        string          `json:"code"`
	Label       string          `json:"label"`
	Description string          `json:"description"`
	Raw         json.RawMessage `json:"-"`
}

func (e *APIError) Error() string {
	if e.Description != "" {
		return fmt.Sprintf("signalplait: %s (%d): %s", e.Code, e.StatusCode, e.Description)
	}
	return fmt.Sprintf("signalplait: %s (%d)", e.Code, e.StatusCode)
}

// Is matches against the Code-rooted sentinels, by text: it is true when the
// error's Code equals the sentinel's message. An APIError with Code
// "invalid_client" satisfies errors.Is(err, ErrInvalidClient), and so would
// errors.New("invalid_client") you made yourself. Any 429 satisfies
// ErrRateLimited, whichever code the answering service used ("rate_limited",
// "too_many_requests", "too_many_exports"). ErrServerError matches only a 5xx
// the server sent without a code of its own; a coded 5xx matches its own
// sentinel (ErrServiceRestarting, ErrTemporarilyUnavailable) instead.
func (e *APIError) Is(target error) bool {
	if target == nil {
		return false
	}
	if target == ErrRateLimited && e.StatusCode == http.StatusTooManyRequests {
		return true
	}
	return e.Code == target.Error()
}

// Decode reads the response body into v, for the fields APIError does not
// model. It reads the body as far as the SDK took it (up to 64 KB, more than
// Body keeps) and fails when the body was cut off past that or is not JSON.
func (e *APIError) Decode(v any) error {
	src := e.rawBody
	if src == "" {
		src = e.Body
	}
	if err := json.Unmarshal([]byte(src), v); err != nil {
		return fmt.Errorf("signalplait: decode error body: %w", err)
	}
	return nil
}

var (
	ErrInvalidRequest      = errors.New("invalid_request")
	ErrInvalidClient       = errors.New("invalid_client")
	ErrInvalidScope        = errors.New("invalid_scope")
	ErrInvalidGrant        = errors.New("invalid_grant")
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

	// ErrSubscriptionExpired: the client's subscription has ended, so the
	// credential gets no access token. Renewing the subscription makes the
	// same credential work again; do not rotate it.
	ErrSubscriptionExpired = errors.New("subscription_expired")
	// ErrTemporarilyUnavailable: the token could not be issued right now (HTTP 503).
	ErrTemporarilyUnavailable = errors.New("temporarily_unavailable")
	// ErrServiceRestarting: the service is stopping for a deploy (HTTP 503 with
	// Retry-After); the same request goes through shortly.
	ErrServiceRestarting = errors.New("service_restarting")

	// Upload outcomes the server names with a code.
	ErrDuplicateUpload        = errors.New("duplicate_upload")
	ErrUploadAlreadyCompleted = errors.New("upload_already_completed")
	ErrUploadBlocked          = errors.New("upload_blocked")
	ErrTooManyRows            = errors.New("too_many_rows")
)

// codeToken is the shape of a machine code: lower-case words joined by
// underscores. A plain sentence in "error" never matches it.
var codeToken = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// ParseAPIError reads an error body off resp and returns a typed *APIError.
// The response body is consumed. Callers should not Close resp.Body
// afterwards; ParseAPIError does so.
func ParseAPIError(resp *http.Response) *APIError {
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))

	var fields map[string]json.RawMessage
	_ = json.Unmarshal(body, &fields)

	errField := stringField(fields, "error")
	// A code is a short lower-case token; anything else the server put there
	// (a sentence, control characters) is not trusted as one.
	code := stringField(fields, "code")
	if !codeToken.MatchString(code) {
		code = ""
	}
	if code == "" {
		if codeToken.MatchString(errField) {
			code = errField
		} else {
			code = codeForStatus(resp.StatusCode)
		}
	}

	apiErr := &APIError{
		StatusCode:  resp.StatusCode,
		Code:        code,
		Description: printable(firstNonEmpty(stringField(fields, "error_description"), notCode(errField, code), stringField(fields, "message")), maxTextRunes),
		Because:     printable(stringField(fields, "because"), maxTextRunes),
		RetryAfter:  retryAfterOf(resp),
		RequestID:   printable(resp.Header.Get("X-Request-Id"), maxRequestIDRunes),
	}
	apiErr.SuggestedFixes = suggestedFixes(fields)
	if raw := stringField(fields, "expiredAt"); raw != "" {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			apiErr.ExpiredAt = &t
		}
	}
	apiErr.rawBody = string(body)
	if len(body) > maxStoredBodyBytes {
		body = body[:maxStoredBodyBytes]
		body = trimPartialRune(body)
	}
	apiErr.Body = string(body)
	return apiErr
}

// trimPartialRune drops a multi-byte character the cut split in two, and only
// that: an invalid byte earlier in the body is the server's, and stays.
func trimPartialRune(b []byte) []byte {
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return b[:i]
			}
			return b
		}
	}
	return b
}

// maxTextRunes and maxRequestIDRunes bound the server-supplied text a caller's
// log line will carry.
const (
	maxTextRunes      = 2048
	maxRequestIDRunes = 128
)

// printable returns s with every control character (a newline, an ANSI escape)
// replaced by a space and at most max runes kept, so a server's text cannot
// forge a log line.
func printable(s string, max int) string {
	if s == "" {
		return s
	}
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if len(out) >= max {
			break
		}
		if unicode.IsControl(r) || (unicode.In(r, unicode.Zl, unicode.Zp, unicode.Cf) && r != '\u200c' && r != '\u200d') {
			r = ' '
		}
		out = append(out, r)
	}
	return string(out)
}

func retryAfterOf(resp *http.Response) time.Duration {
	d, _ := retryAfter(resp, time.Now())
	return d
}

func stringField(fields map[string]json.RawMessage, name string) string {
	raw, ok := fields[name]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

func suggestedFixes(fields map[string]json.RawMessage) []SuggestedFix {
	raw, ok := fields["suggestedFixes"]
	if !ok {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return nil
	}
	out := make([]SuggestedFix, 0, len(items))
	for _, item := range items {
		var fix SuggestedFix
		_ = json.Unmarshal(item, &fix)
		fix.Code = printable(fix.Code, maxRequestIDRunes)
		fix.Label = printable(fix.Label, maxTextRunes)
		fix.Description = printable(fix.Description, maxTextRunes)
		fix.Raw = item
		out = append(out, fix)
	}
	return out
}

// notCode returns s unless it is the code itself, which says nothing a reader
// does not already have.
func notCode(s, code string) string {
	if s == code {
		return ""
	}
	return s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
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

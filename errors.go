package signalplait

import "github.com/signal-plait/sp-golang-sdk/connection"

// APIError is the typed error returned for non-2xx API responses. It is
// re-exported from the connection package so callers can branch on
// signalplait.APIError and the sentinels below without importing
// connection directly.
type APIError = connection.APIError

// Error sentinels matched by *APIError.Is via the Code field. Use:
//
//	if errors.Is(err, signalplait.ErrInvalidClient) { ... }
var (
	ErrInvalidRequest      = connection.ErrInvalidRequest
	ErrInvalidClient       = connection.ErrInvalidClient
	ErrInvalidScope        = connection.ErrInvalidScope
	ErrInvalidGrant        = connection.ErrInvalidGrant
	ErrUnsupportedGrant    = connection.ErrUnsupportedGrant
	ErrUnauthorizedClient  = connection.ErrUnauthorizedClient
	ErrInsufficientScope   = connection.ErrInsufficientScope
	ErrInvalidToken        = connection.ErrInvalidToken
	ErrRateLimited         = connection.ErrRateLimited
	ErrUploadStateConflict = connection.ErrUploadStateConflict
	ErrUploadExpired       = connection.ErrUploadExpired
	ErrPayloadTooLarge     = connection.ErrPayloadTooLarge
	ErrFileRejected        = connection.ErrFileRejected
	ErrNotFound            = connection.ErrNotFound
	ErrNotModified         = connection.ErrNotModified
	ErrForbidden           = connection.ErrForbidden
	ErrServerError         = connection.ErrServerError

	ErrSubscriptionExpired    = connection.ErrSubscriptionExpired
	ErrTemporarilyUnavailable = connection.ErrTemporarilyUnavailable
	ErrServiceRestarting      = connection.ErrServiceRestarting
	ErrDuplicateUpload        = connection.ErrDuplicateUpload
	ErrUploadAlreadyCompleted = connection.ErrUploadAlreadyCompleted
	ErrUploadBlocked          = connection.ErrUploadBlocked
	ErrTooManyRows            = connection.ErrTooManyRows
)

// SuggestedFix is one way out of a guided refusal; see [APIError].SuggestedFixes.
type SuggestedFix = connection.SuggestedFix

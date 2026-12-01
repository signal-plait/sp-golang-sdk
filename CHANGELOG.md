# Changelog

All notable changes to the Signal Plait Go SDK. Format: [Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Versioning: [SemVer](https://semver.org/spec/v2.0.0.html); pre-1.0 the API may change between minor versions.

## [0.2.0] - 2026-12-01

**Minimum Go version: 1.26.** v0.1.0 built with Go 1.22. 1.26 is the oldest release the Go team still supports (it supports the two newest; today that is 1.27 and 1.26). Dependencies are current: `golang.org/x/sync` v0.25.0, and for the shipped mocks `stretchr/testify` v1.12.1 and `objx` v0.8.0.

### Added
- **Upload status calls.** `FileUpload.GetUploadStatus` (one upload; `IfNoneMatch` makes an unchanged status return an error satisfying `ErrNotModified`) and `FileUpload.GetUploadStatuses` (up to 100 uploads in one call; ids the caller cannot see come back in `Unknown`). The new `UploadStatus` carries `Terminal` (will not change again), `Resumable` (the only flag that means sending the bytes again still helps), `ExpiresAt`, `FileIDs`, `Verdict` and `Reason`. Example: `examples/upload_status`.
- `connection.WithSafeRetriesOnly(ctx)`: marks a request the server acts on and must not see twice. `Do` then retries it only on a 429, a 503 or a refused connection, never follows it through a redirect, and the woven exports use it.
- `UploadFileRequest.AutoMerge`: send `false` to process a file but leave merging it into its strands to you.
- `UploadDataResponse.UploadID` (set on every `UploadFile` result), `FileIDs` (the files the upload created; one per stored sheet of a workbook), and the states `VALIDATING` and `ABORTED`. The poll now ends at once on an `ABORTED` upload instead of waiting out its timeout, and keeps a workbook's `Sheets`, `Warnings` and counts when it polls to the end.
- `UploadDataResponse.Sheets` (`[]SheetOutcome`), `SourceFileName`, `StoredSheets` and `SkippedSheets`: an `.xlsx` upload becomes one file per sheet, and each sheet is reported as `stored` (with its `FileID`) or `skipped` (with a `Code` and a user-safe `Reason`). A sheet that cannot be stored no longer fails the whole workbook. `UploadDataResponse.Warnings` (`[]UploadWarning`) carries non-blocking notices, with `WarningIdenticalContentDifferentName`.
- **Errors carry the server's whole answer.** `APIError` gains `Because`, `SuggestedFixes` (the one-decision ways out of a guided refusal: `Code`, `Label`, `Description`, and the full object in `Raw`), `RetryAfter`, `ExpiredAt` and `Decode` (read fields the SDK does not model from `Body`). `fileupload.DuplicateOf(err)` names the file a duplicate upload matched.
- New sentinels for `errors.Is`: `ErrInvalidGrant`, `ErrSubscriptionExpired` (the credential is valid and the subscription ended: renew, do not rotate), `ErrTemporarilyUnavailable`, `ErrServiceRestarting`, `ErrDuplicateUpload`, `ErrUploadAlreadyCompleted`, `ErrUploadBlocked`, `ErrTooManyRows`, and the `fileupload` constants `CodeDuplicateUpload`, `CodeUploadAlreadyCompleted`, `CodeUploadBlocked`, `CodeTooManyRows`. `ErrRateLimited` now matches any 429, whatever code the answering service used (`too_many_requests` from the token endpoint, `too_many_exports`, `rate_limited`).
- `RetryConfig.MaxRetryAfter` (default 30s), described below.

### Changed (behaviour)
- **The token exchange retries.** A network error, a 429 or a 5xx on `/oauth/token` (it answers `503 temporarily_unavailable` when it cannot read the client's subscription) is retried under `Config.Retry`; a refused credential (`invalid_client`, `subscription_expired`, `invalid_scope`) is final and never retried. Each exchange attempt is bounded at 30s.
- **`Retry-After` is bounded and read in both forms.** It sets the wait for any retried response (seconds or an HTTP date), never shorter than the backoff schedule: `Retry-After: 0` does not mean back to back. A wait longer than `RetryConfig.MaxRetryAfter` is no longer slept through: the call returns at once with `*APIError.RetryAfter` set, so you choose whether to wait. The token endpoint asks for 60s after 60 mints in a minute.
- **The default HTTP client no longer has a 30s overall timeout**, which also cut a response body off while it was being read (a large woven export, a slow upload). It now bounds each phase (connect 10s, TLS handshake 10s, response header 5m) and leaves the whole call to your `context`. A `Config.HTTPClient` you pass is used for every call, as a copy: its `Transport` and `Timeout` apply, its `CheckRedirect` is kept for API calls (and defaults to the clear-text refusal below when nil), and the token endpoint is never followed through a redirect.
- A duplicate upload is detected on the uploaded **filename and contents** together. Identical contents under a different filename succeed with an `identical_content_different_name` warning.
- Sending the same data `PUT` under the same `Idempotency-Key` again, within the session's 2 hours, replays the original answer and its status code (the SDK's own retries rely on it).
- **A woven export is not retried after the server may have acted.** `ExportMulti`, and `ExportSingle`/`OpenSingleExport` too (the single export saves a version once its stream completes), save a woven version and the route takes no idempotency key, so a retry could save a second one. It is retried on a refused connection, a 429 and a 503 only; a 500, 502, 504, or a connection lost after the request went out is returned (check `ListVersions` before trying again). They also go out on their own connection, so `net/http` cannot replay them silently on a reused one, and they are never followed through a redirect. Other calls retry as before.
- A 3xx answer is never taken for a download or a JSON payload: every call requires a 2xx. An empty upload goes out with `Content-Length: 0`, and the upload id in a request path is the canonical lower-case form.
- `OpenSingleExport` and `ExportSingle` called with `Mode: ModeMulti` fail before sending anything. They used to send the request, which saves a version on the server, and then discard the answer.

### Security
- Redirects to a plain-http, non-loopback URL are refused, the token endpoint is never followed through a redirect, and `Do` refuses to attach the token to such a URL: the secret and the token never travel in clear text. A `Config` and a `Connection` print with the secret (and, for a `Connection`, the cached token) redacted: `%v`, `%+v`, `%#v` and `%s`, `slog` and `json.Marshal`. A `Config` held in an *unexported* field of your own struct is printed by `fmt` without calling its `String`, so keep it out of structs you print. A redirect from https to http is refused even to a loopback address, a request that is not a GET (an upload `PUT`, a `POST`) is never followed through a redirect at all (the 3xx comes back as the error it is), a refused redirect or an unverifiable certificate is final and not retried, and a `CheckRedirect` you set on your `HTTPClient` runs after, not instead of, that guard. A 401 drops only the token the failed request used, so concurrent 401s cause one new mint, not one each.
- Server-supplied text in an `*APIError` (`Description`, `Because`, `RequestID`, and a `SuggestedFix`'s `Code`, `Label` and `Description`) has control characters, line and paragraph separators and bidi controls replaced and is length-bounded, and `Code` is accepted only as a short lower-case token, so an error line in your log cannot be forged by a response. `APIError.Body` and `SuggestedFix.Raw` are the raw response text, untrusted: do not print them unescaped. JSON answers are read up to 32 MB. A token's lifetime is clamped to 24 hours and a `token_type` other than bearer is refused.
- Calls that return JSON are bounded (2 minutes; 6 for `ExportMulti`) on top of your `context`. A retried upload `PUT` reads from an independent reader per attempt when the body is an `*os.File` or `*bytes.Reader` (anything with `ReadAt`), so a retry never races the transport on the read position; any other `io.ReadSeeker` is rewound and reused, and a failed rewind fails the attempt. A waiting caller's cancelled context no longer fails the other callers sharing a token exchange. `CategorySlug` of `.` or `..` is refused.

### Fixed
- **`APIError.Code` is now the server's code.** The API answers `{"error": "<sentence>", "code": "<code>"}`; v0.1.0 took `Code` from `error`, so for every coded API refusal `Code` held the sentence and no sentinel matched. `Code` now reads `code`, then `error` when it is itself a code (`invalid_client`), then the status. `Description` is the sentence.
- `UploadFile` no longer waits out its poll timeout on an upload the server has aborted.

### Breaking changes and how to migrate
- **Go 1.26 or later is required** (was 1.22). Upgrade the toolchain, or stay on v0.1.0.
- **`AuthBase` and `APIBase` must be `https`** (`http` is accepted only for `localhost` and loopback addresses such as `127.0.0.1` and `::1`). `signalplait.New` returns an error otherwise, so the client secret and bearer token are never sent in clear text. Point every environment at its `https` URL. A base URL may carry no credentials, query or fragment.
- **A rejected duplicate upload answers HTTP 409, code `duplicate_upload`** (it was 422 with an unstructured message). Match `errors.Is(err, signalplait.ErrDuplicateUpload)` instead of the 422 status.
- **`APIError.Code` for an error with only a sentence** (no `code`, not a code in `error`) is now derived from the status (`not_found`, `forbidden`, `invalid_token`, `invalid_request`, ...) where it held the sentence. Code that compared `Code` to prose must move to the sentinels or to `Description`.
- **`fileupload.Service` has two more methods** (`GetUploadStatus`, `GetUploadStatuses`). A type you wrote that implements it by hand needs them; the shipped mocks (regenerated with mockery v3.9.2) already have them, as does `connection/mocks` in its new template.
- `UploadFile` returns an error if the server's init answer carries a non-UUID upload id. When the session was opened and the upload then fails, the error now comes with a response that carries the `UploadID` (check `err` first).
- Anything that relied on the 30s default client timeout to bound a stalled transfer must now set a `context` deadline, or pass an `HTTPClient` with a `Timeout`.

All new response fields are `omitempty` on the wire, so a CSV upload with no warnings decodes as it did in 0.1.0.

## [0.1.0] - 2026-05-19

Initial release.

### Added
- `signalplait.Client` with `FileUpload` and `WovenExport` sub-services.
- OAuth `client_credentials` exchange with cached, auto-refreshed access tokens.
- Automatic retries on 5xx, 429, and network errors with exponential backoff.
- File uploads via `UploadFile` — auto-detected `Content-Type` / `Content-Length`, optional SHA-256 integrity, optional polling until stored.
- Woven-export discovery (`ListVersions`) and downloads in writer- and reader-shaped methods.
- Typed `*APIError` with sentinel errors for `errors.Is`.
- Mockery-generated interface mocks.
- MIT `LICENSE`.

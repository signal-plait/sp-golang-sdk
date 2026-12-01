# Signal Plait Go SDK

The official Go SDK for [Signal Plait](https://signalplait.com). It lets you interact with the functionality the platform exposes through its customer API - data file uploads and woven exports - from your own Go programs, with OAuth token exchange, refresh, and retries handled for you.

Construct one `Client` with your credential, then call typed methods on its sub-services. Everything else (token caching, single-flight refresh, automatic 401-retry, bounded exponential-backoff retry on 5xx / 429 / network errors, `Retry-After`) is invisible to your code.

## Install

```bash
go get github.com/signal-plait/sp-golang-sdk
```

Requires Go 1.26 or later: the oldest Go release the Go team still supports (it supports the two newest).

## Quickstart

```go
package main

import (
    "context"
    "log"
    "os"
    "path/filepath"

    "github.com/google/uuid"
    signalplait "github.com/signal-plait/sp-golang-sdk"
    "github.com/signal-plait/sp-golang-sdk/fileupload"
)

func main() {
    client, err := signalplait.New(signalplait.Config{
        ClientID:     os.Getenv("SP_CLIENT_ID"),
        ClientSecret: os.Getenv("SP_CLIENT_SECRET"),
    })
    if err != nil { log.Fatal(err) }
    defer client.Close()

    f, err := os.Open("nightly.csv")
    if err != nil { log.Fatal(err) }
    defer f.Close()

    resp, err := client.FileUpload.UploadFile(context.Background(), fileupload.UploadFileRequest{
        ClientID:        uuid.MustParse(os.Getenv("SP_CLIENT_UUID")),
        TenantID:        uuid.MustParse(os.Getenv("SP_TENANT_UUID")),
        Filename:        filepath.Base(f.Name()),
        Body:            f,
        ComputeDigest:   true,
        PollUntilStored: true,
    })
    if err != nil { log.Fatal(err) }
    log.Printf("upload state: %s, bytes: %d", resp.State, resp.BytesReceived)
}
```

## Configuration

| Field | Required | Default | Notes |
|---|---|---|---|
| `ClientID` | yes | - | The `spc_...` value from the dashboard. |
| `ClientSecret` | yes | - | The `sp_secret_...` value shown once at create time. |
| `AuthBase` | no | `https://api.signalplait.com/auth` | OAuth token endpoint host. Must be `https` (`http` only for `localhost`). |
| `APIBase` | no | `https://api.signalplait.com/file-upload/customer/v1` | Customer API mount. Same `https` rule. |
| `Scopes` | no | all scopes on the credential | Narrows the access token to a subset. |
| `HTTPClient` | no | connect 10s, TLS handshake 10s, response header 5m; no overall timeout | Reused for token + API calls. The default has no overall `Timeout` because that would cut a long download or upload off partway: bound a call with its `context`. |
| `Logger` | no | no-op `slog.Logger` | Receives debug events for token mints and retries. |
| `UserAgent` | no | `sp-golang-sdk/<version>` | Sent on every outbound request. |
| `Retry` | no | 3 attempts, 200ms initial, 5s cap, 2x multiplier, 50% jitter, `Retry-After` honoured up to 30s | See [Token refresh and retry](#token-refresh-and-retry). |

Recommended env-var conventions (used in the runnable [examples](./examples/)):

```bash
SP_CLIENT_ID         # from the dashboard
SP_CLIENT_SECRET     # one-time copy from the dashboard
SP_CLIENT_UUID       # your Client's UUID
SP_TENANT_UUID       # the tenant you are acting on
SP_WOVEN_UUID        # the woven you want to export
```

## File upload

The [fileupload](./fileupload) package opens an upload session, streams the file body, optionally computes a SHA-256 digest for integrity verification, and (optionally) polls until the server confirms the file is stored or rejected. `UploadFile` does the whole flow; `GetUploadStatus` and `GetUploadStatuses` read the state of uploads already started.

`Body` must be an `io.ReadSeeker` (e.g. `*os.File`, `*bytes.Reader`) so the SDK can size the body in one pass, compute the digest in another, and rewind for the wire write.

`Content-Length` and `Content-Type` are auto-detected: length from the seeker, type from the filename extension (`.csv` -> `text/csv`, `.xlsx` -> `application/vnd.openxmlformats-officedocument.spreadsheetml.sheet`). Override `Content-Type` via the optional `ContentType` field. `Filename` is the name the platform keeps and compares for duplicates, so pass the base name (`nightly.csv`), not a path.

```go
resp, err := client.FileUpload.UploadFile(ctx, fileupload.UploadFileRequest{
    ClientID:        clientUUID,
    TenantID:        tenantUUID,
    Filename:        "nightly.csv",
    Body:            file,
    ComputeDigest:   true,
    PollUntilStored: true,
})
```

The returned `*UploadDataResponse` carries:

| Field | Meaning |
|---|---|
| `UploadID` | The upload session. Keep it to ask about the upload later. |
| `State` | `STORED` / `BLOCKED` / `RECEIVING` / `VALIDATING` / `INIT` / `ABORTED`. |
| `FileIDs` | The files the upload created. A workbook has one per stored sheet, so never assume one id. |
| `Sheets`, `StoredSheets`, `SkippedSheets` | `.xlsx` only: what happened to each tab (`stored` with a `FileID`, or `skipped` with a `Code` and a user-safe `Reason`). A sheet that cannot be stored does not fail the workbook. |
| `Warnings` | Non-blocking notices, e.g. `identical_content_different_name`. |
| `BytesReceived`, `ETag` | Progress and the status version. |

A `BLOCKED` outcome (antivirus verdict or validation failure) surfaces as `errors.Is(err, signalplait.ErrFileRejected)` when `PollUntilStored=true`, and the response returned with the error still carries the `UploadID`. (`ErrUploadBlocked` is the 409 a data `PUT` gets when its session was already blocked.)

### Refusals an upload can meet

Every refusal is an `*APIError`; branch on `errors.Is` (see [Error handling](#error-handling)).

| Sentinel | HTTP | When |
|---|---|---|
| `ErrDuplicateUpload` | 409 | The tenant already holds a file with the same name **and** contents. `fileupload.DuplicateOf(err)` names the existing file when the server did. The same contents under another name succeed with an `identical_content_different_name` warning. |
| `ErrTooManyRows` | 422 | More than 1,000,000 data rows (per sheet for a workbook). The message says how to split the file. |
| `ErrUploadAlreadyCompleted` | 409 | That session already stored its file (sent again under a different idempotency key). It landed: read `fileIds` with `apiErr.Decode`. |
| `ErrUploadBlocked` | 409 | The session was blocked. Start a new upload. |
| `ErrUploadExpired` | 410 | The session is older than 2 hours. Start a new upload. |
| `ErrPayloadTooLarge` | 413 | Over 2 GB. |

### Merging

By default a file whose shape matches an earlier file is merged into that file's strands once processed. To process the file but leave the merge to you, send `AutoMerge` as a pointer to `false`:

```go
manual := false
resp, err := client.FileUpload.UploadFile(ctx, fileupload.UploadFileRequest{
    ClientID: clientUUID, TenantID: tenantUUID, Filename: "trial.csv", Body: file,
    AutoMerge: &manual,
})
```

The file still inherits the classification of the matching file; only the merge is skipped, for every sheet of a workbook, and it lasts for the file.

### Resuming a queue of uploads

A program that keeps uploads queued across restarts can ask about all of them in one call (at most 100 ids) instead of listing every file:

```go
out, err := client.FileUpload.GetUploadStatuses(ctx, fileupload.GetUploadStatusesRequest{
    ClientID: clientUUID, TenantID: tenantUUID, UploadIDs: queued,
})
for _, st := range out.Statuses {
    switch {
    case st.Terminal && st.Verdict == "clean": // landed: adopt st.FileIDs
    case st.Terminal:                          // BLOCKED or ABORTED: st.Reason
    case st.Resumable:                         // the only state worth sending the bytes again
    default:                                   // expired: start a new upload
    }
}
// out.Unknown: expired and swept, never existed, or another client's.
// Never a reason to send again.
```

`Terminal` and `Resumable` are not complements: an expired `INIT` session is neither. `GetUploadStatus` answers for one upload and takes `IfNoneMatch` (the last `ETag`); an unchanged status returns an error satisfying `errors.Is(err, signalplait.ErrNotModified)`. See [examples/upload_status](./examples/upload_status).

## Woven export

The [wovenexport](./wovenexport) package covers the listing and download flow. Most callers run two steps: list what's available, then download a specific version.

| Operation | Method |
|---|---|
| List versions of a woven | `ListVersions(ctx, req)` |
| On-demand single CSV | `ExportSingle(ctx, req, w)` / `OpenSingleExport(ctx, req)` |
| On-demand multi-file index (JSON) | `ExportMulti(ctx, req)` |
| Previously-cut version | `DownloadVersion(ctx, req, w)` / `OpenVersion(ctx, req)` |
| Version snapshot | `DownloadVersionSnapshot(ctx, req, w)` / `OpenVersionSnapshot(ctx, req)` |
| Per-category file in a multi-mode version | `DownloadVersionCategory(ctx, req, w)` / `OpenVersionCategory(ctx, req)` |

Every download has both a `Download*` form that writes into an `io.Writer` you supply and an `Open*` form that returns an `io.ReadCloser` for use in a streaming pipeline.

```go
// 1. Discover the versions you can download.
list, _ := client.WovenExport.ListVersions(ctx, wovenexport.ListVersionsRequest{
    ClientID: clientUUID, TenantID: tenantUUID, WovenID: wovenUUID,
})
for _, v := range list.Versions {
    fmt.Printf("v%d  %s  rows=%d\n", v.VersionNumber, v.ExportedAt.Format("2006-01-02"), v.RowCount)
}

// 2. Save one of them to disk.
out, _ := os.Create("woven.csv")
defer out.Close()
n, err := client.WovenExport.DownloadVersion(ctx, wovenexport.DownloadVersionRequest{
    ClientID: clientUUID, TenantID: tenantUUID, WovenID: wovenUUID,
    VersionID: list.Versions[0].VersionID,
}, out)
```

Use the reader form when you want to stream through a pipeline (gzip, parse) without an intermediate buffer:

```go
rc, _ := client.WovenExport.OpenVersion(ctx, wovenexport.DownloadVersionRequest{
    ClientID: clientUUID, TenantID: tenantUUID, WovenID: wovenUUID, VersionID: 3,
})
defer rc.Close()
csvReader := csv.NewReader(rc)
// ... parse row by row
```

## Error handling

Every non-2xx response from the API surfaces as `*signalplait.APIError`:

```go
type APIError struct {
    StatusCode     int
    Code           string         // machine code to branch on; never empty
    Description    string         // the server's sentence, safe to show a user
    Because        string         // why a request was refused, on a guided refusal
    SuggestedFixes []SuggestedFix // one-decision ways out, in the order to offer them
    RetryAfter     time.Duration  // the server's Retry-After, 0 when none
    ExpiredAt      *time.Time     // subscription_expired only
    Body           string         // raw body, truncated to 8 KB; read other fields with Decode
    RequestID      string         // X-Request-Id if the server set it
}
```

`Code` comes from the server's `code` field, or from `error` when that is a code (the token endpoint's `invalid_client`), or from the status when the server sent only a sentence. `Description` is the sentence for a person.

Branch on category with `errors.Is` against the sentinels:

```go
_, err := client.FileUpload.UploadFile(ctx, req)
switch {
case errors.Is(err, signalplait.ErrInvalidClient):
    // credential rejected; rotate or check env
case errors.Is(err, signalplait.ErrSubscriptionExpired):
    // the subscription ended: API access resumes when it is renewed. Do not rotate the credential.
case errors.Is(err, signalplait.ErrFileRejected):
    // antivirus or validation failure - the error's Description explains why
case errors.Is(err, signalplait.ErrRateLimited):
    // wait apiErr.RetryAfter, then try again
}

var apiErr *signalplait.APIError
if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
    time.Sleep(apiErr.RetryAfter)
}
```

Available sentinels: `ErrInvalidRequest`, `ErrInvalidClient`, `ErrInvalidScope`, `ErrInvalidGrant`, `ErrUnsupportedGrant`, `ErrUnauthorizedClient`, `ErrInsufficientScope`, `ErrInvalidToken`, `ErrSubscriptionExpired`, `ErrTemporarilyUnavailable`, `ErrServiceRestarting`, `ErrRateLimited` (any 429), `ErrUploadStateConflict`, `ErrUploadExpired`, `ErrUploadAlreadyCompleted`, `ErrUploadBlocked`, `ErrDuplicateUpload`, `ErrTooManyRows`, `ErrPayloadTooLarge`, `ErrFileRejected`, `ErrNotFound`, `ErrNotModified`, `ErrForbidden`, `ErrServerError`.

Some refusals are *guided*: besides `Code` and `Description` they carry `Because` and `SuggestedFixes`, each with a `Code`, `Label` and `Description` and, in `Raw`, the request that applies it. Offer them to the user as a choice rather than showing the error alone.

## Token refresh and retry

You should not need to think about this; the SDK handles it. But for the curious:

- The first call to any service method triggers an OAuth `client_credentials` exchange.
- Tokens cache for ~12 minutes (80% of the server's 15-minute TTL). Past that, the next call refreshes.
- Concurrent callers share one in-flight exchange via [`singleflight`](https://pkg.go.dev/golang.org/x/sync/singleflight) - 1000 goroutines hitting an expired cache mint one token, not 1000.
- A 401 on any service call forces a token refresh and retries the request once. A second 401 propagates as `*APIError{Code: "invalid_token"}`.
- 5xx (a 503 while the service restarts included), 429, and network errors retry with exponential backoff + jitter according to `Config.Retry`: 3 attempts by default. The token exchange retries the same way (the token endpoint answers `503 temporarily_unavailable` when it cannot read the subscription).
- `Retry-After` (seconds or an HTTP date) sets the wait, up to `Retry.MaxRetryAfter` (default 30s). A longer wait is not slept: the call returns at once with `*APIError.RetryAfter` set (the token endpoint asks for 60s after 60 mints in a minute), so you decide whether to wait.
- 4xx other than 401 / 429 return immediately as `*APIError`, a refused credential (`invalid_client`, `subscription_expired`) included.
- A retried data `PUT` is safe: it carries an `Idempotency-Key`, so the server never stores the file twice. A retried `init` can leave an unused upload session behind, which expires on its own after 2 hours. `ExportMulti` and the single export (`ExportSingle`, `OpenSingleExport`) save a woven version and the route takes no idempotency key, so they are retried only where the server cannot have acted: a refused connection, a 429, or a 503. A 500, 502 or 504, or a connection lost after the request went out, is returned to you; check `ListVersions` before trying again. Its answer's `downloadUrl` and `s3Key` are the server's: never pass `downloadUrl` to `Connection.Do` yourself (it would carry your token to whatever it names); use `DownloadVersionCategory`.
- Redirects to a plain-http, non-loopback URL are refused, and the token endpoint is never followed through a redirect, so the secret and the token never travel in clear text.
- Calls that return JSON are bounded (2 minutes; 6 for `ExportMulti`) on top of your `context`; downloads and the upload `PUT` are streams and are bounded only by your `context`, so give them a deadline.

## Testing your integration

The sub-packages expose interfaces (`fileupload.Service`, `wovenexport.Service`, `connection.Connection`). In your own tests, depend on the interface and inject a mock. Mockery-generated mocks live in [connection/mocks](./connection/mocks), [fileupload/mocks](./fileupload/mocks), and [wovenexport/mocks](./wovenexport/mocks) and require `github.com/stretchr/testify/mock`.

```go
import (
    "testing"
    "github.com/signal-plait/sp-golang-sdk/fileupload"
    fumocks "github.com/signal-plait/sp-golang-sdk/fileupload/mocks"
)

func TestMyUploader(t *testing.T) {
    mock := fumocks.NewMockService(t)
    mock.EXPECT().UploadFile(...).Return(&fileupload.UploadDataResponse{State: "STORED"}, nil)
    // ... pass mock as the fileupload.Service to your code under test
}
```

## Examples

Three runnable examples live under `./examples/`:

- [`upload_file`](./examples/upload_file/main.go) — push a single file into a tenant, optionally with SHA-256 integrity verification and polling until stored.
- [`download_woven`](./examples/download_woven/main.go) — list a woven's versions and download the latest one to disk.
- [`upload_status`](./examples/upload_status/main.go) — ask about uploads already started: which landed, which can still be sent, which to drop.

Run any of them against a non-production environment with the `SP_*` env vars above set:

```bash
go run ./examples/upload_file
go run ./examples/download_woven
go run ./examples/upload_status
```

## License

Released under the [MIT License](./LICENSE).

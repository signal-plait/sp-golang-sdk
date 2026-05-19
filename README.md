# Signal Plait Go SDK

The official Go SDK for [Signal Plait](https://signalplait.com). It lets you interact with the functionality the platform exposes through its customer API - data file uploads and woven exports - from your own Go programs, with OAuth token exchange, refresh, and retries handled for you.

Construct one `Client` with your credential, then call typed methods on its sub-services. Everything else (token caching, single-flight refresh, automatic 401-retry, exponential-backoff retry on 5xx / 429 / network errors) is invisible to your code.

## Install

```bash
go get github.com/signal-plait/sp-golang-sdk
```

Requires Go 1.22 or later.

## Quickstart

```go
package main

import (
    "context"
    "log"
    "os"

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
        Filename:        f.Name(),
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
| `AuthBase` | no | `https://api.signalplait.com/auth` | OAuth token endpoint host. |
| `APIBase` | no | `https://api.signalplait.com/file-upload/customer/v1` | Customer API mount. |
| `Scopes` | no | all scopes on the credential | Narrows the access token to a subset. |
| `HTTPClient` | no | `&http.Client{Timeout: 30s}` | Reused for token + API calls. |
| `Logger` | no | no-op `slog.Logger` | Receives debug events for token mints and retries. |
| `UserAgent` | no | `sp-golang-sdk/<version>` | Sent on every outbound request. |
| `Retry` | no | 3 attempts, 200ms initial, 5s cap, 2x multiplier, 50% jitter | See [Token refresh and retry](#token-refresh-and-retry). |

Recommended env-var conventions (used in the runnable [examples](./examples/)):

```bash
SP_CLIENT_ID         # from the dashboard
SP_CLIENT_SECRET     # one-time copy from the dashboard
SP_CLIENT_UUID       # your Client's UUID
SP_TENANT_UUID       # the tenant you are acting on
SP_WOVEN_UUID        # the woven you want to export
```

## File upload

The [fileupload](./fileupload) package exposes one method: `UploadFile`. It opens an upload session, streams the file body, optionally computes a SHA-256 digest for integrity verification, and (optionally) polls until the server confirms the file is stored or rejected.

`Body` must be an `io.ReadSeeker` (e.g. `*os.File`, `*bytes.Reader`) so the SDK can size the body in one pass, compute the digest in another, and rewind for the wire write.

`Content-Length` and `Content-Type` are auto-detected: length from the seeker, type from the filename extension (`.csv` -> `text/csv`, `.xlsx` -> `application/vnd.openxmlformats-officedocument.spreadsheetml.sheet`). Override `Content-Type` via the optional `ContentType` field.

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

The returned `*UploadDataResponse` carries `State` (`STORED` / `BLOCKED` / `RECEIVING` / `INIT`), `BytesReceived`, and the server's `ETag`. A `BLOCKED` outcome (antivirus verdict or validation failure) surfaces as `errors.Is(err, signalplait.ErrFileRejected)` when `PollUntilStored=true`.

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
    StatusCode  int
    Code        string  // matches the JSON "error" field
    Description string  // matches "error_description"
    Body        string  // raw body for debugging
    RequestID   string  // X-Request-Id if the server set it
}
```

Branch on category with `errors.Is` against the sentinels:

```go
_, err := client.FileUpload.UploadFile(ctx, req)
switch {
case errors.Is(err, signalplait.ErrInvalidClient):
    // credential rejected; rotate or check env
case errors.Is(err, signalplait.ErrFileRejected):
    // antivirus or validation failure - resp.Reason explains why
case errors.Is(err, signalplait.ErrPayloadTooLarge):
    // file larger than 2 GB or Content-Length mismatch
case errors.Is(err, signalplait.ErrRateLimited):
    // 60-min token mints or otherwise; back off
}
```

Available sentinels: `ErrInvalidRequest`, `ErrInvalidClient`, `ErrInvalidScope`, `ErrUnsupportedGrant`, `ErrUnauthorizedClient`, `ErrInsufficientScope`, `ErrInvalidToken`, `ErrRateLimited`, `ErrUploadStateConflict`, `ErrUploadExpired`, `ErrPayloadTooLarge`, `ErrFileRejected`, `ErrNotFound`, `ErrNotModified`, `ErrForbidden`, `ErrServerError`.

## Token refresh and retry

You should not need to think about this; the SDK handles it. But for the curious:

- The first call to any service method triggers an OAuth `client_credentials` exchange.
- Tokens cache for ~12 minutes (80% of the server's 15-minute TTL). Past that, the next call refreshes.
- Concurrent callers share one in-flight exchange via [`singleflight`](https://pkg.go.dev/golang.org/x/sync/singleflight) - 1000 goroutines hitting an expired cache mint one token, not 1000.
- A 401 on any service call forces a token refresh and retries the request once. A second 401 propagates as `*APIError{Code: "invalid_token"}`.
- 5xx, 429, and network errors retry with exponential backoff + jitter according to `Config.Retry`. `Retry-After` on a 429 is honoured.
- 4xx other than 401 / 429 return immediately as `*APIError`.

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

Two runnable examples live under `./examples/`:

- [`upload_file`](./examples/upload_file/main.go) — push a single file into a tenant, optionally with SHA-256 integrity verification and polling until stored.
- [`download_woven`](./examples/download_woven/main.go) — list a woven's versions and download the latest one to disk.

Run either against staging with the `SP_*` env vars above set:

```bash
go run ./examples/upload_file
go run ./examples/download_woven
```

## License

Released under the [MIT License](./LICENSE).

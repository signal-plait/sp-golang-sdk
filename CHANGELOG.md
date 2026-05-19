# Changelog

All notable changes to the Signal Plait Go SDK. Format: [Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Versioning: [SemVer](https://semver.org/spec/v2.0.0.html); pre-1.0 the API may change between minor versions.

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

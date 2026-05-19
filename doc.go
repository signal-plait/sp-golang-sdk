// Package signalplait is the Go SDK for the Signal Plait customer API.
//
// It wraps the OAuth 2.1 client_credentials token exchange and the
// customer-facing file-upload and woven-export HTTP endpoints behind a
// typed Go surface.
//
// Quick start:
//
//	client, err := signalplait.New(signalplait.Config{
//	    ClientID:     os.Getenv("SP_CLIENT_ID"),
//	    ClientSecret: os.Getenv("SP_CLIENT_SECRET"),
//	})
//	if err != nil { ... }
//	resp, err := client.FileUpload.UploadFile(ctx, fileupload.UploadFileRequest{
//	    ClientID: clientUUID, TenantID: tenantUUID,
//	    Filename: "nightly.csv", Body: f,
//	})
//
// Token exchange, caching, refresh, and 401 retry are handled
// automatically by the [connection] package and are invisible to the
// caller. Errors from the API surface as [*APIError] with a Code field
// that matches sentinel values via errors.Is.
package signalplait

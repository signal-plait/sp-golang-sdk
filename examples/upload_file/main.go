// Command upload_file is a runnable demonstration of uploading a single
// file into Signal Plait using the Go SDK. It prints the final upload
// state (STORED or BLOCKED), bytes received, and ETag.
//
// Required env:
//
//	SP_CLIENT_ID, SP_CLIENT_SECRET  - from the dashboard
//	SP_CLIENT_UUID, SP_TENANT_UUID  - the Client and Tenant to act on
//	SP_INPUT_FILE                   - path to the file to upload
//
// Optional env:
//
//	SP_AUTH_BASE, SP_API_BASE       - override production endpoints
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/google/uuid"

	signalplait "github.com/signal-plait/sp-golang-sdk"
	"github.com/signal-plait/sp-golang-sdk/fileupload"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	client, err := signalplait.New(signalplait.Config{
		ClientID:     mustEnv("SP_CLIENT_ID"),
		ClientSecret: mustEnv("SP_CLIENT_SECRET"),
		AuthBase:     os.Getenv("SP_AUTH_BASE"),
		APIBase:      os.Getenv("SP_API_BASE"),
		Logger:       logger,
	})
	if err != nil {
		fatal("build client: %v", err)
	}
	defer client.Close()

	clientID := mustUUID("SP_CLIENT_UUID")
	tenantID := mustUUID("SP_TENANT_UUID")
	inputPath := mustEnv("SP_INPUT_FILE")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	in, err := os.Open(inputPath)
	if err != nil {
		fatal("open input: %v", err)
	}
	defer in.Close()

	logger.Info("uploading", "path", inputPath)
	result, err := client.FileUpload.UploadFile(ctx, fileupload.UploadFileRequest{
		ClientID:        clientID,
		TenantID:        tenantID,
		Filename:        in.Name(),
		Body:            in,
		ComputeDigest:   true,
		PollUntilStored: true,
	})
	if err != nil {
		fatal("upload: %v", err)
	}
	logger.Info("upload complete",
		"state", result.State,
		"bytes", result.BytesReceived,
		"etag", result.ETag,
	)
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		fatal("missing env %s", key)
	}
	return v
}

func mustUUID(key string) uuid.UUID {
	v, err := uuid.Parse(mustEnv(key))
	if err != nil {
		fatal("invalid UUID in %s: %v", key, err)
	}
	return v
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "ERROR: "+format+"\n", args...)
	os.Exit(1)
}

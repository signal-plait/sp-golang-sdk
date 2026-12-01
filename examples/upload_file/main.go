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
//	SP_AUTO_MERGE=false             - process the file but leave merging it to you
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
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

	req := fileupload.UploadFileRequest{
		ClientID:        clientID,
		TenantID:        tenantID,
		Filename:        filepath.Base(in.Name()),
		Body:            in,
		ComputeDigest:   true,
		PollUntilStored: true,
	}
	if os.Getenv("SP_AUTO_MERGE") == "false" {
		off := false
		req.AutoMerge = &off
	}

	logger.Info("uploading", "path", inputPath)
	result, err := client.FileUpload.UploadFile(ctx, req)
	if err != nil {
		reportUploadError(err)
		os.Exit(1)
	}
	logger.Info("upload complete",
		"uploadId", result.UploadID,
		"state", result.State,
		"bytes", result.BytesReceived,
		"etag", result.ETag,
		"fileIds", result.FileIDs,
	)
	for _, w := range result.Warnings {
		logger.Warn("upload warning", "code", w.Code, "message", w.Message)
	}
}

// reportUploadError branches on the typed refusals an upload can meet.
func reportUploadError(err error) {
	switch {
	case errors.Is(err, signalplait.ErrDuplicateUpload):
		if dup, ok := fileupload.DuplicateOf(err); ok {
			fmt.Fprintf(os.Stderr, "ERROR: already uploaded as file %s (%s)\n", dup.FileID, dup.FileName)
			return
		}
		fmt.Fprintln(os.Stderr, "ERROR: a file with this name and contents already exists")
	case errors.Is(err, signalplait.ErrTooManyRows):
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
	case errors.Is(err, signalplait.ErrSubscriptionExpired):
		fmt.Fprintln(os.Stderr, "ERROR: the subscription has ended; API access resumes when it is renewed")
	default:
		fmt.Fprintf(os.Stderr, "ERROR: upload: %v\n", err)
	}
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

// Command download_woven is a runnable demonstration of discovering and
// downloading a woven version with the Signal Plait Go SDK. It lists the
// available versions for a given woven, picks the most recent one, and
// downloads it to disk.
//
// Required env:
//
//	SP_CLIENT_ID, SP_CLIENT_SECRET  - from the dashboard
//	SP_CLIENT_UUID, SP_TENANT_UUID  - the Client and Tenant to act on
//	SP_WOVEN_UUID                   - the woven to read versions from
//	SP_OUTPUT_FILE                  - path to write the downloaded CSV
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
	"github.com/signal-plait/sp-golang-sdk/wovenexport"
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
	wovenID := mustUUID("SP_WOVEN_UUID")
	outputPath := mustEnv("SP_OUTPUT_FILE")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	logger.Info("listing versions", "wovenId", wovenID)
	list, err := client.WovenExport.ListVersions(ctx, wovenexport.ListVersionsRequest{
		ClientID: clientID,
		TenantID: tenantID,
		WovenID:  wovenID,
		PageSize: 5,
	})
	if err != nil {
		fatal("list versions: %v", err)
	}
	if len(list.Versions) == 0 {
		fatal("no versions exist for this woven; run an export first")
	}
	for _, v := range list.Versions {
		logger.Info("found version",
			"versionNumber", v.VersionNumber,
			"exportedAt", v.ExportedAt.Format(time.DateOnly),
			"rows", v.RowCount,
			"mode", v.ExportMode,
		)
	}

	latest := list.Versions[0]

	out, err := os.Create(outputPath)
	if err != nil {
		fatal("create output: %v", err)
	}
	defer out.Close()

	logger.Info("downloading version", "versionNumber", latest.VersionNumber, "out", outputPath)
	n, err := client.WovenExport.DownloadVersion(ctx, wovenexport.DownloadVersionRequest{
		ClientID:  clientID,
		TenantID:  tenantID,
		WovenID:   wovenID,
		VersionID: latest.VersionID,
	}, out)
	if err != nil {
		fatal("download: %v", err)
	}
	logger.Info("download complete", "bytes", n)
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

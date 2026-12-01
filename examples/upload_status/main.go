// Command upload_status asks Signal Plait about uploads already started, the
// call a program makes on boot to learn which of its queued uploads landed,
// which can still be sent, and which to drop. It prints one line per upload.
//
// Required env:
//
//	SP_CLIENT_ID, SP_CLIENT_SECRET  - from the dashboard
//	SP_CLIENT_UUID, SP_TENANT_UUID  - the Client and Tenant to act on
//	SP_UPLOAD_IDS                   - comma-separated upload ids (at most 100)
//
// Optional env:
//
//	SP_AUTH_BASE, SP_API_BASE       - override production endpoints
package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	signalplait "github.com/signal-plait/sp-golang-sdk"
	"github.com/signal-plait/sp-golang-sdk/fileupload"
)

func main() {
	client, err := signalplait.New(signalplait.Config{
		ClientID:     mustEnv("SP_CLIENT_ID"),
		ClientSecret: mustEnv("SP_CLIENT_SECRET"),
		AuthBase:     os.Getenv("SP_AUTH_BASE"),
		APIBase:      os.Getenv("SP_API_BASE"),
	})
	if err != nil {
		fatal("build client: %v", err)
	}
	defer client.Close()

	var ids []uuid.UUID
	for _, raw := range strings.Split(mustEnv("SP_UPLOAD_IDS"), ",") {
		id, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil {
			fatal("invalid upload id %q: %v", raw, err)
		}
		ids = append(ids, id)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	out, err := client.FileUpload.GetUploadStatuses(ctx, fileupload.GetUploadStatusesRequest{
		ClientID:  mustUUID("SP_CLIENT_UUID"),
		TenantID:  mustUUID("SP_TENANT_UUID"),
		UploadIDs: ids,
	})
	if err != nil {
		fatal("status: %v", err)
	}

	for _, st := range out.Statuses {
		switch {
		case st.Terminal && st.Verdict == "clean":
			fmt.Printf("%s  stored, files %v\n", st.UploadID, st.FileIDs)
		case st.Terminal:
			fmt.Printf("%s  %s: %s\n", st.UploadID, st.State, st.Reason)
		case st.Resumable:
			fmt.Printf("%s  %s, send the bytes again before %v\n", st.UploadID, st.State, st.ExpiresAt)
		default:
			fmt.Printf("%s  %s, expired: start a new upload\n", st.UploadID, st.State)
		}
	}
	for _, id := range out.Unknown {
		fmt.Printf("%s  unknown: drop it, and start a new upload if the file is still wanted\n", id)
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

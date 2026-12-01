package signalplait_test

import (
	"errors"
	"testing"

	signalplait "github.com/signal-plait/sp-golang-sdk"
)

func TestAPIError_IsMatchesSentinelByCode(t *testing.T) {
	cases := []struct {
		code     string
		sentinel error
	}{
		{"invalid_client", signalplait.ErrInvalidClient},
		{"invalid_scope", signalplait.ErrInvalidScope},
		{"rate_limited", signalplait.ErrRateLimited},
		{"upload_state_conflict", signalplait.ErrUploadStateConflict},
		{"file_rejected", signalplait.ErrFileRejected},
		{"not_modified", signalplait.ErrNotModified},
	}
	for _, c := range cases {
		err := &signalplait.APIError{StatusCode: 400, Code: c.code}
		if !errors.Is(err, c.sentinel) {
			t.Errorf("errors.Is(%q, %v) = false; want true", c.code, c.sentinel)
		}
	}
}

func TestAPIError_IsDoesNotMatchUnrelatedSentinel(t *testing.T) {
	err := &signalplait.APIError{StatusCode: 401, Code: "invalid_client"}
	if errors.Is(err, signalplait.ErrFileRejected) {
		t.Error("invalid_client must not match ErrFileRejected")
	}
}

func TestAPIError_ErrorIncludesCodeAndStatus(t *testing.T) {
	err := &signalplait.APIError{StatusCode: 401, Code: "invalid_client", Description: "bad creds"}
	msg := err.Error()
	if msg == "" {
		t.Fatal("expected non-empty Error()")
	}
	for _, want := range []string{"invalid_client", "401", "bad creds"} {
		if !contains(msg, want) {
			t.Errorf("Error() %q missing %q", msg, want)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestAPIError_IsMatchesTheCodesAddedSince0_1(t *testing.T) {
	cases := []struct {
		code     string
		sentinel error
	}{
		{"invalid_grant", signalplait.ErrInvalidGrant},
		{"subscription_expired", signalplait.ErrSubscriptionExpired},
		{"temporarily_unavailable", signalplait.ErrTemporarilyUnavailable},
		{"service_restarting", signalplait.ErrServiceRestarting},
		{"duplicate_upload", signalplait.ErrDuplicateUpload},
		{"upload_already_completed", signalplait.ErrUploadAlreadyCompleted},
		{"upload_blocked", signalplait.ErrUploadBlocked},
		{"too_many_rows", signalplait.ErrTooManyRows},
	}
	for _, c := range cases {
		if !errors.Is(&signalplait.APIError{StatusCode: 409, Code: c.code}, c.sentinel) {
			t.Errorf("errors.Is(%q, %v) = false; want true", c.code, c.sentinel)
		}
	}
}

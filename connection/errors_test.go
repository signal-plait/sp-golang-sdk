package connection_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/signal-plait/sp-golang-sdk/connection"
)

func respond(status int, header http.Header, body string) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{
		StatusCode: status,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestParseAPIError_ReadsBothServerShapes(t *testing.T) {
	cases := []struct {
		name         string
		status       int
		body         string
		wantCode     string
		wantDesc     string
		wantSentinel error
	}{
		{
			name:         "OAuth shape: the error field is the code",
			status:       401,
			body:         `{"error":"invalid_client","error_description":"Client authentication failed."}`,
			wantCode:     "invalid_client",
			wantDesc:     "Client authentication failed.",
			wantSentinel: connection.ErrInvalidClient,
		},
		{
			name:         "API shape: the error field is a sentence and code is the code",
			status:       409,
			body:         `{"error":"A file named x.csv with these contents already exists.","code":"duplicate_upload"}`,
			wantCode:     "duplicate_upload",
			wantDesc:     "A file named x.csv with these contents already exists.",
			wantSentinel: connection.ErrDuplicateUpload,
		},
		{
			name:         "a bare sentence with no code takes its code from the status",
			status:       404,
			body:         `{"error":"invalid wovenId"}`,
			wantCode:     "not_found",
			wantDesc:     "invalid wovenId",
			wantSentinel: connection.ErrNotFound,
		},
		{
			name:         "a middleware token-shaped error is a code",
			status:       403,
			body:         `{"error":"insufficient_scope","required_scope":"customer:woven-export"}`,
			wantCode:     "insufficient_scope",
			wantSentinel: connection.ErrInsufficientScope,
		},
		{
			name:         "the sign-in shape: message is the sentence",
			status:       403,
			body:         `{"error":"subscription_expired","message":"Your organization's subscription has expired.","expiredAt":"2026-10-31T00:00:00Z"}`,
			wantCode:     "subscription_expired",
			wantDesc:     "Your organization's subscription has expired.",
			wantSentinel: connection.ErrSubscriptionExpired,
		},
		{
			name:         "a prose 401 is an invalid token",
			status:       401,
			body:         `{"error":"token expired"}`,
			wantCode:     "invalid_token",
			wantDesc:     "token expired",
			wantSentinel: connection.ErrInvalidToken,
		},
		{
			name:         "a body that is not JSON takes its code from the status",
			status:       502,
			body:         `<html>Bad gateway</html>`,
			wantCode:     "server_error",
			wantSentinel: connection.ErrServerError,
		},
		{
			name:         "a coded 503 restart",
			status:       503,
			body:         `{"error":"The service is restarting; send the request again.","code":"service_restarting"}`,
			wantCode:     "service_restarting",
			wantDesc:     "The service is restarting; send the request again.",
			wantSentinel: connection.ErrServiceRestarting,
		},
		{
			name:         "the token endpoint's 503",
			status:       503,
			body:         `{"error":"temporarily_unavailable","error_description":"The token could not be issued right now; try again shortly."}`,
			wantCode:     "temporarily_unavailable",
			wantSentinel: connection.ErrTemporarilyUnavailable,
		},
		{
			name:         "a resource over the row limit",
			status:       422,
			body:         `{"error":"This file has more than 1,000,000 data rows.","code":"too_many_rows"}`,
			wantCode:     "too_many_rows",
			wantSentinel: connection.ErrTooManyRows,
		},
		{
			name:         "invalid_grant from the token endpoint",
			status:       400,
			body:         `{"error":"invalid_grant","error_description":"The grant or the requested resource is invalid."}`,
			wantCode:     "invalid_grant",
			wantSentinel: connection.ErrInvalidGrant,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			apiErr := connection.ParseAPIError(respond(c.status, nil, c.body))
			if apiErr.Code != c.wantCode {
				t.Errorf("Code = %q, want %q", apiErr.Code, c.wantCode)
			}
			if c.wantDesc != "" && apiErr.Description != c.wantDesc {
				t.Errorf("Description = %q, want %q", apiErr.Description, c.wantDesc)
			}
			if !errors.Is(apiErr, c.wantSentinel) {
				t.Errorf("errors.Is(%v, %v) = false", apiErr, c.wantSentinel)
			}
		})
	}
}

func TestParseAPIError_RateLimitAnswersMatchErrRateLimitedWhateverTheirCode(t *testing.T) {
	// The token endpoint says too_many_requests, an export says too_many_exports.
	for _, body := range []string{
		`{"error":"too_many_requests","error_description":"client_id has exceeded its per-minute /oauth/token budget"}`,
		`{"error":"too many active exports","code":"too_many_exports"}`,
		`{"error":"slow down"}`,
	} {
		apiErr := connection.ParseAPIError(respond(429, nil, body))
		if !errors.Is(apiErr, connection.ErrRateLimited) {
			t.Errorf("body %s: a 429 should satisfy ErrRateLimited (code %q)", body, apiErr.Code)
		}
	}
	// And only a 429 does.
	if errors.Is(connection.ParseAPIError(respond(400, nil, `{"error":"too_many_requests"}`)), connection.ErrRateLimited) {
		t.Error("a 400 must not satisfy ErrRateLimited")
	}
}

func TestParseAPIError_ReadsTheGuidedRefusal(t *testing.T) {
	body := `{
	  "error": "this entity's rules are not in groups yet, so a groupId has nothing to name",
	  "code": "rule_groups_not_migrated",
	  "because": "Rule groups are on for this entity, but its rules have not been put into groups yet.",
	  "suggestedFixes": [
	    {"code":"send_without_group","label":"Save the rule without a group.","description":"The rule is saved on the entity's rule order.","request":{"method":"POST","path":"/v1/x"}},
	    {"code":"migrate_entity","label":"Put this entity's rules into groups."}
	  ]
	}`
	apiErr := connection.ParseAPIError(respond(409, nil, body))

	if apiErr.Code != "rule_groups_not_migrated" {
		t.Errorf("Code = %q", apiErr.Code)
	}
	if !strings.HasPrefix(apiErr.Because, "Rule groups are on") {
		t.Errorf("Because = %q", apiErr.Because)
	}
	if len(apiErr.SuggestedFixes) != 2 {
		t.Fatalf("SuggestedFixes = %d, want 2", len(apiErr.SuggestedFixes))
	}
	first := apiErr.SuggestedFixes[0]
	if first.Code != "send_without_group" || first.Label != "Save the rule without a group." || first.Description == "" {
		t.Errorf("first fix = %+v", first)
	}
	if !strings.Contains(string(first.Raw), `"path":"/v1/x"`) {
		t.Errorf("Raw should keep the fields the SDK does not model, got %s", first.Raw)
	}
	if apiErr.SuggestedFixes[1].Code != "migrate_entity" {
		t.Errorf("second fix = %+v", apiErr.SuggestedFixes[1])
	}
}

func TestParseAPIError_ReadsRetryAfterBothForms(t *testing.T) {
	seconds := connection.ParseAPIError(respond(429, http.Header{"Retry-After": {"60"}}, `{"error":"too_many_requests"}`))
	if seconds.RetryAfter != 60*time.Second {
		t.Errorf("RetryAfter = %s, want 60s", seconds.RetryAfter)
	}

	when := time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat)
	dated := connection.ParseAPIError(respond(503, http.Header{"Retry-After": {when}}, `{"error":"x","code":"service_restarting"}`))
	if dated.RetryAfter < 80*time.Second || dated.RetryAfter > 91*time.Second {
		t.Errorf("RetryAfter from an HTTP date = %s, want about 90s", dated.RetryAfter)
	}

	none := connection.ParseAPIError(respond(503, nil, `{"error":"x"}`))
	if none.RetryAfter != 0 {
		t.Errorf("RetryAfter = %s, want 0 with no header", none.RetryAfter)
	}
	junk := connection.ParseAPIError(respond(503, http.Header{"Retry-After": {"soon"}}, `{}`))
	if junk.RetryAfter != 0 {
		t.Errorf("RetryAfter = %s for an unreadable header, want 0", junk.RetryAfter)
	}
}

func TestParseAPIError_ReadsExpiredAt(t *testing.T) {
	apiErr := connection.ParseAPIError(respond(403, nil,
		`{"error":"subscription_expired","message":"m","expiredAt":"2026-10-31T00:00:00Z"}`))
	if apiErr.ExpiredAt == nil || !apiErr.ExpiredAt.Equal(time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("ExpiredAt = %v", apiErr.ExpiredAt)
	}
	bad := connection.ParseAPIError(respond(403, nil, `{"error":"subscription_expired","expiredAt":"yesterday"}`))
	if bad.ExpiredAt != nil {
		t.Errorf("an unparseable expiredAt must be left unset, got %v", bad.ExpiredAt)
	}
}

func TestParseAPIError_BoundsWhatItKeepsAndReads(t *testing.T) {
	huge := `{"error":"sentence","code":"too_many_rows","pad":"` + strings.Repeat("x", 200*1024) + `"}`
	apiErr := connection.ParseAPIError(respond(422, nil, huge))
	if len(apiErr.Body) > 8*1024 {
		t.Errorf("Body kept %d bytes, want at most 8192", len(apiErr.Body))
	}
	// 200 KB is past what is read, so the body is not parseable and the code
	// falls back to the status: the cap is what keeps a hostile body bounded.
	if apiErr.Code != "file_rejected" {
		t.Errorf("Code = %q, want the status-derived file_rejected for a body past the read cap", apiErr.Code)
	}

	// A body under the read cap but over the kept cap still parses.
	mid := `{"error":"sentence","code":"too_many_rows","pad":"` + strings.Repeat("x", 20*1024) + `"}`
	midErr := connection.ParseAPIError(respond(422, nil, mid))
	if midErr.Code != "too_many_rows" {
		t.Errorf("Code = %q for a 20 KB body, want too_many_rows", midErr.Code)
	}
	if len(midErr.Body) != 8*1024 {
		t.Errorf("Body kept %d bytes, want 8192", len(midErr.Body))
	}
}

func TestAPIError_DecodeReadsFieldsTheSDKDoesNotModel(t *testing.T) {
	apiErr := connection.ParseAPIError(respond(409, nil,
		`{"error":"done","code":"upload_already_completed","fileIds":["b71e4c08-2a93-4f5d-8e10-6c2af9d31b57"]}`))
	var body struct {
		FileIDs []string `json:"fileIds"`
	}
	if err := apiErr.Decode(&body); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if len(body.FileIDs) != 1 || body.FileIDs[0] != "b71e4c08-2a93-4f5d-8e10-6c2af9d31b57" {
		t.Errorf("FileIDs = %v", body.FileIDs)
	}

	notJSON := connection.ParseAPIError(respond(502, nil, `<html>`))
	if err := notJSON.Decode(&body); err == nil {
		t.Error("Decode of a non-JSON body should fail")
	}
}

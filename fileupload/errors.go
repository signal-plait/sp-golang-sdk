package fileupload

import (
	"errors"

	"github.com/signal-plait/sp-golang-sdk/connection"
)

// DuplicateOf returns the file a rejected duplicate upload matched, when err is
// the duplicate_upload refusal (HTTP 409) and the server named the file. The
// server leaves the file out when two identical uploads race each other, so a
// false result for a duplicate refusal is possible: branch on the code, not on
// this.
func DuplicateOf(err error) (*DuplicateFile, bool) {
	var apiErr *connection.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != CodeDuplicateUpload {
		return nil, false
	}
	var body struct {
		Duplicate *DuplicateFile `json:"duplicate"`
	}
	if apiErr.Decode(&body) != nil || body.Duplicate == nil {
		return nil, false
	}
	return body.Duplicate, true
}

package fileupload

import "time"

// SetJSONCallTimeout shortens the per-call bound for a test and returns the undo.
func SetJSONCallTimeout(d time.Duration) (restore func()) {
	old := jsonCallTimeout
	jsonCallTimeout = d
	return func() { jsonCallTimeout = old }
}

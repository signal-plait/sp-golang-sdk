package wovenexport

import "time"

// SetJSONCallTimeout shortens the per-call bound for a test and returns the undo.
func SetJSONCallTimeout(d time.Duration) (restore func()) {
	oldJSON, oldMulti := jsonCallTimeout, multiExportTimeout
	jsonCallTimeout, multiExportTimeout = d, d
	return func() { jsonCallTimeout, multiExportTimeout = oldJSON, oldMulti }
}

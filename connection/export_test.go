package connection

import "time"

// SetTokenExchangeTimeout shortens one exchange attempt's bound for a test and returns the undo.
func SetTokenExchangeTimeout(d time.Duration) (restore func()) {
	old := tokenExchangeTimeout
	tokenExchangeTimeout = d
	return func() { tokenExchangeTimeout = old }
}

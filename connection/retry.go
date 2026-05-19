package connection

import (
	"math"
	"math/rand"
	"net/http"
	"strconv"
	"time"
)

// RetryConfig controls how Connection.Do retries 5xx, 429, and network
// errors. Zero values are replaced with sensible defaults by
// applyRetryDefaults at construction time.
type RetryConfig struct {
	MaxAttempts       int
	InitialBackoff    time.Duration
	MaxBackoff        time.Duration
	BackoffMultiplier float64
	Jitter            float64
	RetryableStatuses []int
}

func applyRetryDefaults(r RetryConfig) RetryConfig {
	if r.MaxAttempts <= 0 {
		r.MaxAttempts = 3
	}
	if r.InitialBackoff <= 0 {
		r.InitialBackoff = 200 * time.Millisecond
	}
	if r.MaxBackoff <= 0 {
		r.MaxBackoff = 5 * time.Second
	}
	if r.BackoffMultiplier <= 1 {
		r.BackoffMultiplier = 2.0
	}
	if r.Jitter < 0 {
		r.Jitter = 0
	}
	if r.Jitter == 0 {
		r.Jitter = 0.5
	}
	if r.Jitter > 1 {
		r.Jitter = 1
	}
	if len(r.RetryableStatuses) == 0 {
		r.RetryableStatuses = []int{
			http.StatusInternalServerError,
			http.StatusBadGateway,
			http.StatusServiceUnavailable,
			http.StatusGatewayTimeout,
			http.StatusTooManyRequests,
		}
	}
	return r
}

// isRetryable reports whether a given HTTP status is in the retryable set.
func (r RetryConfig) isRetryable(status int) bool {
	for _, s := range r.RetryableStatuses {
		if s == status {
			return true
		}
	}
	return false
}

// backoffDelay computes the wait before the next attempt. If the last
// response carried a Retry-After header (typical for 429 and some 503),
// that overrides the exponential schedule.
//
// attempt is 1-based: attempt=1 is the wait before the second send.
func (r RetryConfig) backoffDelay(attempt int, lastResp *http.Response, rng *rand.Rand) time.Duration {
	if d, ok := retryAfter(lastResp); ok {
		return d
	}
	exp := float64(r.InitialBackoff) * math.Pow(r.BackoffMultiplier, float64(attempt-1))
	if exp > float64(r.MaxBackoff) {
		exp = float64(r.MaxBackoff)
	}
	low := exp * (1 - r.Jitter)
	high := exp * (1 + r.Jitter)
	if rng == nil {
		return time.Duration(exp)
	}
	return time.Duration(low + rng.Float64()*(high-low))
}

// retryAfter parses the Retry-After header. It supports the integer-seconds
// form; the HTTP-date form (RFC 7231) is accepted but the SDK falls back
// to the schedule rather than parsing dates, since stale clocks make
// date-based waits risky.
func retryAfter(resp *http.Response) (time.Duration, bool) {
	if resp == nil {
		return 0, false
	}
	raw := resp.Header.Get("Retry-After")
	if raw == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
		return time.Duration(n) * time.Second, true
	}
	return 0, false
}

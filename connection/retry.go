package connection

import (
	"errors"
	"math"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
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

	// MaxRetryAfter bounds how long the SDK waits on a server's Retry-After.
	// A response asking for a longer wait is not retried: it is returned to
	// the caller (as an *APIError whose RetryAfter says how long to wait), so a
	// call never sleeps for minutes unseen. Default 30s.
	MaxRetryAfter time.Duration
}

const defaultMaxRetryAfter = 30 * time.Second

// maxRetryAfterSeconds clamps a parsed Retry-After (about 68 years) so the
// conversion to a Duration cannot overflow.
const maxRetryAfterSeconds = 1<<31 - 1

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
	if r.MaxRetryAfter <= 0 {
		r.MaxRetryAfter = defaultMaxRetryAfter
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

// waitTooLong reports whether the server asked, in Retry-After, for a longer
// wait than the SDK will sit through.
func (r RetryConfig) waitTooLong(resp *http.Response) bool {
	d, ok := retryAfter(resp, time.Now())
	return ok && d > r.MaxRetryAfter
}

// backoffDelay computes the wait before the next attempt: the longer of the
// exponential schedule and the last response's Retry-After (typical for 429
// and 503); the caller has already checked it is within MaxRetryAfter.
//
// attempt is 1-based: attempt=1 is the wait before the second send.
func (r RetryConfig) backoffDelay(attempt int, lastResp *http.Response, rng *rand.Rand) time.Duration {
	scheduled := r.scheduledDelay(attempt, rng)
	if d, ok := retryAfter(lastResp, time.Now()); ok && d > scheduled {
		return d
	}
	// A Retry-After of 0, or a date already past, is not "retry at once": the
	// schedule still spaces the attempts.
	return scheduled
}

// scheduledDelay is the exponential schedule, jittered, for attempt (1-based).
func (r RetryConfig) scheduledDelay(attempt int, rng *rand.Rand) time.Duration {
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

// retryAfter parses the Retry-After header: delay-seconds, or an HTTP-date
// measured against now. A date in the past is a zero wait.
func retryAfter(resp *http.Response, now time.Time) (time.Duration, bool) {
	if resp == nil {
		return 0, false
	}
	raw := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if raw == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(raw, "-") {
		n, err = maxRetryAfterSeconds, nil // a number too large to hold: a very long wait
	}
	if err == nil && n >= 0 {
		if n > maxRetryAfterSeconds {
			n = maxRetryAfterSeconds
		}
		return time.Duration(n) * time.Second, true
	}
	if t, err := http.ParseTime(raw); err == nil {
		if d := t.Sub(now); d > 0 {
			return d, true
		}
		return 0, true
	}
	return 0, false
}

package webhookservice

import (
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	firstDelay  = 10 * time.Second
	delayFactor = 3
	maxDelay    = 12 * time.Hour
)

// retryDelay returns how long to wait after a failed attempt, the first one is 1. The
// ten attempts of the default are spread over about 21 hours. The delay differs by up
// to 20 percent, so that a receiver does not get everything again at the same moment.
func retryDelay(attempt int64, retryAfter time.Duration) time.Duration {
	delay := firstDelay
	for i := int64(1); i < attempt && delay < maxDelay; i++ {
		delay *= delayFactor
	}
	delay = min(delay, maxDelay)
	delay += time.Duration((rand.Float64()*0.4 - 0.2) * float64(delay)) //nolint:gosec // not a secret

	return max(delay, min(retryAfter, maxDelay))
}

// parseRetryAfter returns the time of a Retry-After header, which has seconds or a date.
func parseRetryAfter(header http.Header, now time.Time) time.Duration {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.Duration(min(max(seconds, 0), int64(maxDelay/time.Second))) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return max(date.Sub(now), 0)
	}

	return 0
}

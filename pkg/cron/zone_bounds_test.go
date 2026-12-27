package cron

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// limited fails the test instead of the whole package if fn does not return.
func limited(t *testing.T, name string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second): // it takes milliseconds
		t.Fatalf("%s: no end", name)
	}
}

// The end of a zone can be wrong, see zoneBounds.
func TestNextWithWrongZoneBounds(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	t.Cleanup(func() { zoneBounds = time.Time.ZoneBounds })
	for name, end := range map[string]func(t time.Time) time.Time{
		"the time itself":      func(t time.Time) time.Time { return t },
		"an earlier time":      func(t time.Time) time.Time { return t.Add(-time.Hour) },
		"a nanosecond later":   func(t time.Time) time.Time { return t.Add(1) },
		"less than one minute": func(t time.Time) time.Time { return t.Add(59 * time.Second) },
		"none":                 func(time.Time) time.Time { return time.Time{} },
	} {
		zoneBounds = func(at time.Time) (time.Time, time.Time) {
			start, _ := at.ZoneBounds()
			return start, end(at)
		}
		limited(t, name, func() {
			schedule, err := Parse("30 3 * * *", berlin)
			if assert.NoError(t, err, name) {
				next := schedule.Next(time.Date(2028, 12, 30, 12, 0, 0, 0, time.UTC))
				assert.True(t, time.Date(2028, 12, 31, 2, 30, 0, 0, time.UTC).Equal(next), "%s: %s", name, next)
			}
			_, err = Parse("0 0 30 2 *", berlin)
			assert.ErrorContains(t, err, "never", name)
		})
	}
}

// On December 31 of a leap year, some versions of Go return a wrong end of the zone.
func TestNextAtTheEndOfALeapYear(t *testing.T) {
	for zone, times := range map[string][]string{
		"Europe/Berlin":    {"2028-12-30 03:30 +0100", "2028-12-31 03:30 +0100", "2029-01-01 03:30 +0100"},
		"America/New_York": {"2028-12-30 03:30 -0500", "2028-12-31 03:30 -0500", "2029-01-01 03:30 -0500"},
		"Pacific/Chatham":  {"2028-12-30 03:30 +1345", "2028-12-31 03:30 +1345", "2029-01-01 03:30 +1345"},
	} {
		limited(t, zone, func() {
			location, err := time.LoadLocation(zone)
			if !assert.NoError(t, err) {
				return
			}
			schedule, err := Parse("30 3 * * *", location)
			if !assert.NoError(t, err) {
				return
			}
			at := time.Date(2028, 12, 29, 20, 0, 0, 0, location)
			for _, expected := range times {
				at = schedule.Next(at)
				assert.Equal(t, expected, at.Format("2006-01-02 15:04 -0700"))
			}
			_, err = Parse("@yearly", location)
			assert.NoError(t, err)
		})
	}
}

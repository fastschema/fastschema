package cron_test

import (
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/pkg/cron"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const layout = "2006-01-02 15:04 -0700"

// next returns the times after start, in the time zone.
func next(t *testing.T, spec, zone, start string, n int) (times []string) {
	t.Helper()
	location, err := time.LoadLocation(zone)
	require.NoError(t, err)
	schedule, err := cron.Parse(spec, location)
	require.NoError(t, err, spec)
	at, err := time.Parse(layout, start)
	require.NoError(t, err)
	for range n {
		at = schedule.Next(at)
		times = append(times, at.In(location).Format(layout))
	}
	return times
}

func TestNext(t *testing.T) {
	for _, test := range []struct {
		spec, start string
		times       []string
	}{
		{"* * * * *", "2026-01-31 23:58 +0000", []string{"2026-01-31 23:59 +0000", "2026-02-01 00:00 +0000"}},
		{"*/20 * * * *", "2026-01-01 00:00 +0000", []string{"2026-01-01 00:20 +0000", "2026-01-01 00:40 +0000", "2026-01-01 01:00 +0000"}},
		{"5/25 3 * * *", "2026-01-01 00:00 +0000", []string{"2026-01-01 03:05 +0000", "2026-01-01 03:30 +0000", "2026-01-01 03:55 +0000", "2026-01-02 03:05 +0000"}},
		{"0 9-17/4,20 * * mon-fri", "2026-01-02 16:00 +0000", []string{"2026-01-02 17:00 +0000", "2026-01-02 20:00 +0000", "2026-01-05 09:00 +0000"}},
		{"0 0 * * 7", "2026-01-01 00:00 +0000", []string{"2026-01-04 00:00 +0000", "2026-01-11 00:00 +0000"}},
		{"0 0 * * 5-7", "2026-01-01 00:00 +0000", []string{"2026-01-02 00:00 +0000", "2026-01-03 00:00 +0000", "2026-01-04 00:00 +0000", "2026-01-09 00:00 +0000"}},
		// Either of the two days, unless one of them is *.
		{"0 0 13 * FRI", "2026-01-01 00:00 +0000", []string{"2026-01-02 00:00 +0000", "2026-01-09 00:00 +0000", "2026-01-13 00:00 +0000"}},
		// A step also begins with *, so both days must match.
		{"0 0 */2 * MON", "2026-12-28 00:00 +0000", []string{"2027-01-11 00:00 +0000", "2027-01-25 00:00 +0000", "2027-02-01 00:00 +0000"}},
		{"0 0 1 * */2", "2026-12-28 00:00 +0000", []string{"2027-04-01 00:00 +0000", "2027-05-01 00:00 +0000", "2027-06-01 00:00 +0000"}},
		// A value with a step goes on to the end of the field, which is 7 for the weekday.
		{"0 0 * * 1/2", "2026-12-27 00:00 +0000", []string{"2026-12-28 00:00 +0000", "2026-12-30 00:00 +0000", "2027-01-01 00:00 +0000", "2027-01-03 00:00 +0000"}},
		{"0 0 31 * *", "2026-01-31 00:00 +0000", []string{"2026-03-31 00:00 +0000", "2026-05-31 00:00 +0000"}},
		{"30 4 29 2 *", "2026-01-01 00:00 +0000", []string{"2028-02-29 04:30 +0000", "2032-02-29 04:30 +0000"}},
		{"0 0 29 feb *", "2096-03-01 00:00 +0000", []string{"2104-02-29 00:00 +0000"}},
		{"@hourly", "2026-01-01 00:00 +0000", []string{"2026-01-01 01:00 +0000"}},
		{"@daily", "2026-01-01 00:00 +0000", []string{"2026-01-02 00:00 +0000"}},
		{"@weekly", "2026-01-01 00:00 +0000", []string{"2026-01-04 00:00 +0000"}},
		{"@monthly", "2026-01-01 00:00 +0000", []string{"2026-02-01 00:00 +0000"}},
		{"@yearly", "2026-01-01 00:00 +0000", []string{"2027-01-01 00:00 +0000"}},
	} {
		assert.Equal(t, test.times, next(t, test.spec, "UTC", test.start, len(test.times)), test.spec)
	}

	assert.Equal(t, []string{"2026-01-01 02:30 +0545", "2026-01-02 02:30 +0545"},
		next(t, "30 2 * * *", "Asia/Kathmandu", "2025-12-31 20:00 +0000", 2))
}

func TestNextIsAfterTheTime(t *testing.T) {
	schedule, err := cron.Parse("* * * * *", time.UTC)
	require.NoError(t, err)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, start, schedule.Next(start.Add(-time.Nanosecond)))
	assert.Equal(t, start.Add(time.Minute), schedule.Next(start))
	assert.Equal(t, start.Add(time.Minute), schedule.Next(start.Add(59*time.Second)))
}

func TestNextWhenTheClockChanges(t *testing.T) {
	for _, test := range []struct {
		name, spec, zone, start string
		times                   []string
	}{
		{
			"a missing time runs when the clock has changed", "30 2 * * *", "Europe/Berlin", "2026-03-28 00:00 +0000",
			[]string{"2026-03-28 02:30 +0100", "2026-03-29 03:00 +0200", "2026-03-30 02:30 +0200"},
		},
		{
			"several missing times run once", "0,20,40 2 * * *", "Europe/Berlin", "2026-03-28 02:00 +0000",
			[]string{"2026-03-29 03:00 +0200", "2026-03-30 02:00 +0200"},
		},
		{
			"a missing time and the next one are the same", "0 2,3 * * *", "Europe/Berlin", "2026-03-28 03:00 +0000",
			[]string{"2026-03-29 03:00 +0200", "2026-03-30 02:00 +0200"},
		},
		{
			"a repeated time runs once", "30 2 * * *", "Europe/Berlin", "2026-10-24 12:00 +0000",
			[]string{"2026-10-25 02:30 +0200", "2026-10-26 02:30 +0100"},
		},
		{
			"every hour goes on without a gap", "30 * * * *", "Europe/Berlin", "2026-03-28 23:45 +0000",
			[]string{"2026-03-29 01:30 +0100", "2026-03-29 03:30 +0200"},
		},
		{
			"every hour goes on in the repeated hour", "30 * * * *", "Europe/Berlin", "2026-10-25 00:00 +0000",
			[]string{"2026-10-25 02:30 +0200", "2026-10-25 02:30 +0100", "2026-10-25 03:30 +0100"},
		},
		{
			"midnight is missing", "0 0 * * *", "Africa/Cairo", "2026-04-23 12:00 +0000",
			[]string{"2026-04-24 01:00 +0300", "2026-04-25 00:00 +0300"},
		},
		{
			"midnight is missing on the only day", "0 0 24 4 *", "Africa/Cairo", "2026-01-01 00:00 +0000",
			[]string{"2026-04-24 01:00 +0300"},
		},
		{
			"midnight is repeated", "30 23 * * *", "Africa/Cairo", "2026-10-29 12:00 +0000",
			[]string{"2026-10-29 23:30 +0300", "2026-10-30 23:30 +0200"},
		},
		{
			"a change of half an hour", "15 2 * * *", "Australia/Lord_Howe", "2026-10-03 00:00 +0000",
			[]string{"2026-10-04 02:30 +1100", "2026-10-05 02:15 +1100"},
		},
		{
			"a repeated half hour", "45 1 * * *", "Australia/Lord_Howe", "2026-04-04 00:00 +0000",
			[]string{"2026-04-05 01:45 +1100", "2026-04-06 01:45 +1030"},
		},
		{
			// The clock changes at 2:45, so the next full hour of real time is 4:00.
			"a change that is not at a full hour", "0 3 * * *", "Pacific/Chatham", "2027-09-25 12:00 +0000",
			[]string{"2027-09-26 03:45 +1345", "2027-09-27 03:00 +1345"},
		},
		{
			"a day is missing", "0 12 30 12 *", "Pacific/Apia", "2011-12-01 00:00 +0000",
			[]string{"2011-12-31 00:00 +1400", "2012-12-30 12:00 +1400"},
		},
	} {
		assert.Equal(t, test.times, next(t, test.spec, test.zone, test.start, len(test.times)), test.name)
	}
}

func TestParseErrors(t *testing.T) {
	for spec, message := range map[string]string{
		"":                  "five fields",
		"* * * *":           "five fields",
		"0 * * * * *":       "five fields",
		"@every 1m":         "@hourly",
		"@reboot":           "@hourly",
		"60 * * * *":        "minute",
		"-1 * * * *":        "minute",
		"+1 * * * *":        "minute",
		"* 24 * * *":        "hour",
		"* * 0 * *":         "day of the month",
		"* * 32 * *":        "day of the month",
		"* * * 13 *":        "month",
		"* * * january *":   "month",
		"* * * * 8":         "day of the week",
		"* * L * *":         "day of the month",
		"*/0 * * * *":       "minute",
		"*/60 * * * *":      "minute",
		"5-1 * * * *":       "minute",
		"1,,2 * * * *":      "minute",
		"1-2-3 * * * *":     "minute",
		"1/2/3 * * * *":     "minute",
		"0 0 30 2 *":        "never",
		"0 0 31 4,6,9,11 *": "never",
	} {
		_, err := cron.Parse(spec, time.UTC)
		require.Error(t, err, spec)
		assert.Contains(t, err.Error(), message, spec)
		assert.Contains(t, err.Error(), strings.TrimSpace(spec))
	}
}

// Package cron calculates the times of a schedule with the five fields of cron.
package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// maxYears is how long a schedule can wait for its next time. The longest wait is for
// February 29, because 2100 has none.
const maxYears = 9

var shortcuts = map[string]string{
	"@hourly":  "0 * * * *",
	"@daily":   "0 0 * * *",
	"@weekly":  "0 0 * * 0",
	"@monthly": "0 0 1 * *",
	"@yearly":  "0 0 1 1 *",
}

type field struct {
	name     string
	min, max int
	names    []string // of the values from min
}

var fields = []field{
	{name: "minute", max: 59},
	{name: "hour", max: 23},
	{name: "day of the month", min: 1, max: 31},
	{name: "month", min: 1, max: 12, names: strings.Fields("jan feb mar apr may jun jul aug sep oct nov dec")},
	// 0 and 7 are Sunday.
	{name: "day of the week", max: 7, names: strings.Fields("sun mon tue wed thu fri sat")},
}

// Schedule is a parsed schedule in a time zone. Each set has one bit for every value.
type Schedule struct {
	minutes, hours, days, months, weekdays uint64

	// anyDay and anyWeekday tell that the field begins with *. If neither does, one
	// matching day is enough.
	anyDay, anyWeekday bool
	// anyHour is for schedules that follow the time that really passes, see Next.
	anyHour  bool
	location *time.Location
}

// Parse reads five fields, or one of @hourly, @daily, @weekly, @monthly and @yearly.
// A field is *, or a list of values and ranges, each with an optional step. Months and
// days of the week can have their English names with three letters.
func Parse(spec string, location *time.Location) (*Schedule, error) {
	spec = strings.TrimSpace(spec)
	expanded := spec
	if strings.HasPrefix(spec, "@") {
		if expanded = shortcuts[spec]; expanded == "" {
			return nil, fmt.Errorf("invalid schedule %q: use @hourly, @daily, @weekly, @monthly, @yearly or five fields", spec)
		}
	}

	parts := strings.Fields(expanded)
	if len(parts) != len(fields) {
		return nil, fmt.Errorf("invalid schedule %q: it must have five fields: minute, hour, day of the month, month and day of the week", spec)
	}

	sets := make([]uint64, len(fields))
	for i, part := range parts {
		var ok bool
		if sets[i], ok = fields[i].parse(part); !ok {
			return nil, fmt.Errorf("invalid schedule %q: %q is not valid for the %s", spec, part, fields[i].name)
		}
	}

	s := &Schedule{
		minutes: sets[0], hours: sets[1], days: sets[2], months: sets[3], weekdays: sets[4] | sets[4]>>7,
		anyHour: parts[1][0] == '*', anyDay: parts[2][0] == '*', anyWeekday: parts[4][0] == '*',
		location: location,
	}
	// The start is always the same, so that a schedule is not valid on some days only. It
	// matters for a February 29 on certain days of the week, which can be 40 years away.
	if s.Next(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)).IsZero() {
		return nil, fmt.Errorf("invalid schedule %q: it never runs", spec)
	}

	return s, nil
}

func (f *field) parse(text string) (set uint64, ok bool) {
	for item := range strings.SplitSeq(text, ",") {
		values, stepText, hasStep := strings.Cut(item, "/")
		from, to, step := f.min, f.max, 1
		if values != "*" {
			first, last, isRange := strings.Cut(values, "-")
			if from, ok = f.value(first); !ok {
				return 0, false
			}
			if isRange {
				if to, ok = f.value(last); !ok || to < from {
					return 0, false
				}
			} else if !hasStep {
				to = from
			}
		}
		if hasStep {
			if step, ok = number(stepText); !ok || step < 1 || step > f.max {
				return 0, false
			}
		}

		for value := from; value <= to; value += step {
			set |= 1 << value
		}
	}

	return set, true
}

func (f *field) value(text string) (int, bool) {
	for i, name := range f.names {
		if strings.EqualFold(text, name) {
			return f.min + i, true
		}
	}

	value, ok := number(text)
	return value, ok && value >= f.min && value <= f.max
}

// number does not accept a sign.
func number(text string) (int, bool) {
	value, err := strconv.ParseUint(text, 10, 8)
	return int(value), err == nil
}

// zoneBounds is a variable for the tests. Some versions of Go, such as 1.26.0 and 1.27.0,
// return an end that is not after the time on December 31 of a leap year. Each step of Next
// must be at least a minute, whatever the answer is.
var zoneBounds = time.Time.ZoneBounds

// Next returns the first time after the given one, or the zero time if there is none
// for years.
//
// When the clock changes, a schedule with fixed hours runs once for each of its days: a
// time that does not exist runs right after the change, and one that exists twice runs
// the first time. If the field for the hours begins with *, nothing is moved or left
// out, so that a job for every hour also runs in both of the repeated hours.
func (s *Schedule) Next(after time.Time) time.Time {
	// The offsets of time zones are whole minutes, so this is also the start of a
	// minute there.
	t := after.Truncate(time.Minute).Add(time.Minute).In(s.location)
	for limit := t.AddDate(maxYears, 0, 0); t.Before(limit); {
		if s.runsAt(t) {
			return t
		}

		if s.matchesHour(t) {
			t = t.Add(time.Minute)
			continue
		}

		// Steps of real time never miss or repeat an hour of the clock.
		next := t.Add(time.Duration(60-t.Minute()) * time.Minute)
		_, change := zoneBounds(t)
		if change = change.Truncate(time.Minute); change.After(t) && change.Before(next) {
			next = change.In(s.location)
		}
		t = next
	}

	return time.Time{}
}

func (s *Schedule) runsAt(t time.Time) bool {
	if s.anyHour {
		return s.matches(t)
	}

	change, _ := zoneBounds(t)
	if change.IsZero() {
		return s.matches(t)
	}

	_, before := change.Add(-time.Second).Zone()
	_, now := t.Zone()
	moved := time.Duration(now-before) * time.Second
	if t.Before(change.Add(-moved)) {
		return false // the clock showed this time before the change
	}
	if t.Equal(change) && moved > 0 {
		// The clock would show these times without the change.
		first := t.In(time.FixedZone("", before))
		for missing := first; missing.Before(first.Add(moved)); missing = missing.Add(time.Minute) {
			if s.matches(missing) {
				return true
			}
		}
	}

	return s.matches(t)
}

func (s *Schedule) matches(t time.Time) bool {
	return s.matchesHour(t) && has(s.minutes, t.Minute())
}

// matchesHour reports whether the hour can have a time of the schedule.
func (s *Schedule) matchesHour(t time.Time) bool {
	if !has(s.hours, t.Hour()) || !has(s.months, int(t.Month())) {
		return false
	}

	day, weekday := has(s.days, t.Day()), has(s.weekdays, int(t.Weekday()))
	if s.anyDay || s.anyWeekday {
		return day && weekday
	}

	return day || weekday
}

func has(set uint64, value int) bool { return set&(1<<value) != 0 }

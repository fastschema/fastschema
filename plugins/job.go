package plugins

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"

	"github.com/fastschema/fastschema/pkg/cron"
	"github.com/fastschema/qjs"

	// Time zones also work on systems that do not have their data, such as Windows and
	// small container images.
	_ "time/tzdata"
)

const (
	defaultJobTimeout = time.Minute
	maxJobTimeout     = time.Hour
	maxJobName        = 100
)

var jobNameRegexp = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Job is a function that a plugin runs on a schedule.
type Job struct {
	plugin   *Plugin
	name     string
	function string
	schedule string
	times    *cron.Schedule
	timezone *time.Location
	timeout  time.Duration
}

func (j *Job) Plugin() string                 { return j.plugin.name }
func (j *Job) Name() string                   { return j.name }
func (j *Job) Schedule() string               { return j.schedule }
func (j *Job) Timezone() string               { return j.timezone.String() }
func (j *Job) Timeout() time.Duration         { return j.timeout }
func (j *Job) Next(after time.Time) time.Time { return j.times.Next(after) }
func (j *Job) errorf(format string, a ...any) error {
	return jobError(j.plugin.name, j.name, format, a...)
}

func jobError(plugin, job, format string, a ...any) error {
	return fmt.Errorf("plugin %s: job %q: %w", plugin, job, fmt.Errorf(format, a...))
}

// Jobs returns the jobs of all plugins. They are known after Config.
func (m *Manager) Jobs() (jobs []*Job) {
	for _, plugin := range m.sorted() {
		jobs = append(jobs, plugin.jobs...)
	}

	return jobs
}

// JobsEnabled returns whether this instance of the app runs the jobs.
func (m *Manager) JobsEnabled() bool {
	for _, plugin := range m.plugins {
		return plugin.access.jobs
	}

	return false
}

// MaxJobs returns how many jobs run at the same time.
func (m *Manager) MaxJobs() int {
	for _, plugin := range m.plugins {
		return plugin.access.maxJobs
	}

	return 0
}

// AddJob adds a function that runs on a schedule.
func (ac *AppConfig) AddJob(options *qjs.Value) error {
	if ac.closed {
		return fmt.Errorf("plugin %s: AddJob can only be used in Config", ac.plugin.name)
	}

	job, err := ac.plugin.newJob(options)
	if err != nil {
		// The script can catch the exception, or Config can be async and nothing waits
		// for its promise.
		ac.jobError = errors.Join(ac.jobError, err)
		return err
	}

	ac.plugin.jobs = append(ac.plugin.jobs, job)
	return nil
}

func (p *Plugin) newJob(options *qjs.Value) (*Job, error) {
	if options == nil || !options.IsObject() || options.IsArray() {
		return nil, fmt.Errorf("plugin %s: AddJob needs an object with name, schedule and run", p.name)
	}

	job := &Job{plugin: p, timezone: time.UTC, timeout: defaultJobTimeout}
	name := options.GetPropertyStr("name")
	defer name.Free()
	if name.IsString() {
		job.name = name.String()
	}
	if len(job.name) > maxJobName || !jobNameRegexp.MatchString(job.name) {
		return nil, job.errorf("the name must be a string of 1 to %d letters, digits, - and _", maxJobName)
	}
	for _, other := range p.jobs {
		if other.name == job.name {
			return nil, job.errorf("the name is used twice")
		}
	}

	names, err := options.GetOwnPropertyNames()
	if err != nil {
		return nil, job.errorf("%w", err)
	}
	for _, name := range names {
		value := options.GetPropertyStr(name)
		err := job.set(name, value)
		value.Free()
		if err != nil {
			return nil, job.errorf("%w", err)
		}
	}

	if job.function == "" {
		return nil, job.errorf("run is missing")
	}
	if job.times, err = cron.Parse(job.schedule, job.timezone); err != nil {
		return nil, job.errorf("%w", err)
	}

	return job, nil
}

func (j *Job) set(option string, value *qjs.Value) (err error) {
	switch option {
	case "name":
	case "schedule":
		if !value.IsString() {
			return errors.New("the schedule must be a string")
		}
		j.schedule = value.String()
	case "run":
		return j.plugin.WithJSFuncName(value, func(jsFuncName string) { j.function = jsFuncName })
	case "timezone":
		if value.IsUndefined() {
			return nil
		}
		// "Local" would be another one on each server.
		name := value.String()
		if !value.IsString() || name == "" || name == "Local" {
			return errors.New("the timezone must be a name such as Europe/Berlin")
		}
		if j.timezone, err = time.LoadLocation(name); err != nil {
			return fmt.Errorf("the timezone %q is unknown", name)
		}
	case "timeout":
		if value.IsUndefined() {
			return nil
		}
		seconds := math.NaN()
		if value.IsNumber() {
			seconds = value.Float64()
		}
		if seconds != math.Trunc(seconds) || !(seconds >= 1 && seconds <= maxJobTimeout.Seconds()) {
			return fmt.Errorf("the timeout must be a whole number of seconds from 1 to %.0f", maxJobTimeout.Seconds())
		}
		j.timeout = time.Duration(seconds) * time.Second
	default:
		return fmt.Errorf("unknown option %q", option)
	}

	return nil
}

package jobservice

import (
	"net/http"
	"net/url"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/missingtable"
)

// CreateResource adds the routes for the jobs, if there are any. Every handler checks
// that a root user sends the request, because permissions could be given to other roles.
func (s *JobService) CreateResource(api *fs.Resource) {
	if !s.HasJobs() {
		return
	}

	api.Group(resourceName, &fs.Meta{Prefix: "/plugin/job"}).
		Add(fs.NewResource("list", s.List, &fs.Meta{Get: "/"})).
		Add(fs.NewResource("run", s.Run, &fs.Meta{Post: "/:plugin/:name/run", Args: fs.Args{
			"plugin": fs.CreateArg(fs.TypeString, "The name of the plugin"),
			"name":   fs.CreateArg(fs.TypeString, "The name of the job"),
		}}))
}

// resourceName is not "plugin", which an app can already use for its own group.
const resourceName = "plugin-job"

// JobInfo describes a job and its last run.
type JobInfo struct {
	Plugin   string `json:"plugin"`
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Timezone string `json:"timezone"`
	Timeout  int    `json:"timeout"` // seconds

	NextRunAt *time.Time `json:"next_run_at"`
	Running   bool       `json:"running"` // or waiting for other jobs

	// State is empty if the job has never run. Otherwise it is waiting, running, success,
	// failed, or interrupted if the instance of the app has stopped during the run.
	State         string     `json:"state"`
	Error         string     `json:"error"`
	ScheduledAt   *time.Time `json:"scheduled_at"` // of the last run
	StartedAt     *time.Time `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at"`
	DurationMS    int64      `json:"duration_ms"`
	LastSuccessAt *time.Time `json:"last_success_at"` // when the last successful run started
}

// JobList has the jobs of all plugins.
type JobList struct {
	// Enabled is false if the instance of the app that answers runs no jobs.
	Enabled bool       `json:"enabled"`
	Items   []*JobInfo `json:"items"`
}

func (s *JobService) checkAccess(c fs.Context) error {
	user := c.User()
	if user == nil {
		return errors.Unauthorized("Only root users can manage jobs")
	}
	if !user.IsRoot() {
		return errors.Forbidden("Only root users can manage jobs")
	}

	return nil
}

func (s *JobService) List(c fs.Context, _ any) (*JobList, error) {
	if err := s.checkAccess(c); err != nil {
		return nil, err
	}

	ids := make([]any, 0, len(s.jobs))
	for _, j := range s.jobs {
		ids = append(ids, j.id)
	}
	rows, err := s.store().rows(c, ids...)
	if err != nil {
		return nil, s.failed(c, err)
	}

	list := &JobList{Enabled: !s.options.Disabled, Items: make([]*JobInfo, 0, len(s.jobs))}
	for _, j := range s.jobs {
		list.Items = append(list.Items, describe(j, rows[j.id], s.options.Clock.Now()))
	}

	return list, nil
}

// Run starts a job now and does not wait for its end.
func (s *JobService) Run(c fs.Context, _ any) (*JobInfo, error) {
	if err := s.checkAccess(c); err != nil {
		return nil, err
	}

	var j *job
	for _, other := range s.jobs {
		if other.Plugin() == pathArg(c, "plugin") && other.Name() == pathArg(c, "name") {
			j = other
		}
	}
	if j == nil {
		return nil, errors.NotFound("The job does not exist")
	}
	if s.options.Disabled {
		return nil, errors.Forbidden("This instance of the app runs no jobs. Remove APP_PLUGIN_JOBS=false to use them")
	}

	begin, err := s.startNow(c, j)
	if err != nil {
		return nil, err
	}

	s.app.Logger().Infof("plugin %s: job %s: started by the user %s", j.Plugin(), j.Name(), c.User().Username)
	return describe(j, begin, s.options.Clock.Now()), nil
}

func (s *JobService) failed(c fs.Context, err error) error {
	return missingtable.Error(c, s.app.DB(), err, missingTable, fs.PluginJobTable)
}

// pathArg returns a part of the path, which is still encoded.
func pathArg(c fs.Context, name string) string {
	if value, err := url.PathUnescape(c.Arg(name)); err == nil {
		return value
	}

	return c.Arg(name)
}

var conflict = errors.CreateErrorFn(http.StatusConflict)

func describe(j *job, row *fs.PluginJob, now time.Time) *JobInfo {
	info := &JobInfo{
		Plugin: j.Plugin(), Name: j.Name(), Schedule: j.Schedule(), Timezone: j.Timezone(),
		Timeout: int(j.Timeout().Seconds()),
	}
	if next := j.Next(now); !next.IsZero() {
		next = next.UTC()
		info.NextRunAt = &next
	}
	if row == nil {
		return info
	}

	info.Running = isLeased(row, now)
	info.State, info.Error, info.DurationMS = row.State, row.Error, row.DurationMS
	if !info.Running && (row.State == stateRunning || row.State == stateWaiting) {
		info.State = stateInterrupted
	}
	info.ScheduledAt, info.StartedAt = optionalTime(row.ScheduledAt), optionalTime(row.StartedAt)
	info.FinishedAt, info.LastSuccessAt = optionalTime(row.FinishedAt), optionalTime(row.LastSuccessAt)

	return info
}

// optionalTime converts milliseconds since 1970.
func optionalTime(ms int64) *time.Time {
	if ms == 0 {
		return nil
	}

	t := time.UnixMilli(ms).UTC()
	return &t
}

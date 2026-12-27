package fs

import (
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

const (
	// PluginJobSchema is the name of the schema of PluginJob. It is not available in the
	// content API, for anyone.
	PluginJobSchema = "_plugin_job"
	PluginJobTable  = "_plugin_job"
)

// PluginJob is the state of a job of a plugin, which all instances of the app share. The
// times are in milliseconds since 1970, because the databases compare the times of
// columns in different ways.
type PluginJob struct {
	_      any       `json:"-" fs:"name=_plugin_job;namespace=_plugin_job;label_field=name;disable_timestamp"`
	ID     uuid.UUID `json:"id" fs:"type=uuid"` // made of the plugin and the name
	Plugin string    `json:"plugin" fs:"size=255"`
	Name   string    `json:"name" fs:"size=255"`

	// DueAt is the last scheduled time that was run or skipped. No instance runs this
	// time or an earlier one again.
	DueAt int64 `json:"due_at"`

	// The last run. Its state is waiting, running, success or failed.
	ScheduledAt int64  `json:"scheduled_at"`
	StartedAt   int64  `json:"started_at"`
	FinishedAt  int64  `json:"finished_at"` // 0 while it runs
	DurationMS  int64  `json:"duration_ms"`
	State       string `json:"state" fs:"size=20"`
	Error       string `json:"error" fs:"type=text"`

	// LastSuccessAt is when the last successful run started.
	LastSuccessAt int64 `json:"last_success_at"`

	// Lease belongs to the instance that runs the job. If LeaseUntil has passed, the
	// instance has stopped without an end of the run.
	Lease      string `json:"lease" fs:"size=36"`
	LeaseUntil int64  `json:"lease_until"`
}

func (j PluginJob) Schema() *schema.Schema {
	return &schema.Schema{Fields: []*schema.Field{}}
}

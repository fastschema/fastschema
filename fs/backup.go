package fs

import (
	"time"

	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

const (
	// BackupSchema is the name of the schema of Backup. It is not available in the content
	// API, for anyone, and only exists if backups are turned on.
	BackupSchema = "_backup"
	BackupTable  = "_backups"

	// The states of a backup.
	BackupRunning = "running"
	BackupSuccess = "success"
	BackupFailed  = "failed"

	// BackupLease is how long a backup counts as running after the last sign of life of its
	// instance. A migration waits a little longer.
	BackupLease = 90 * time.Second
)

// Backup is a backup that the server has made or makes now. The times are in milliseconds
// since 1970.
type Backup struct {
	_     any       `json:"-" fs:"name=_backup;namespace=_backups;label_field=file;disable_timestamp"`
	ID    uuid.UUID `json:"id" fs:"type=uuid"`
	File  string    `json:"file" fs:"size=100"`
	State string    `json:"state" fs:"size=20"` // running, success or failed
	// Slot is the same for all backups that run, so that the database only accepts one.
	Slot       string `json:"slot" fs:"size=36;unique"`
	LeaseUntil int64  `json:"lease_until"` // of the instance that makes it
	Error      string `json:"error" fs:"type=text"`
	CreatedBy  string `json:"created_by" fs:"size=255"`
	StartedAt  int64  `json:"started_at"`
	FinishedAt int64  `json:"finished_at"`

	Size        int64  `json:"size"` // of the file, in bytes
	Records     int64  `json:"records"`
	Tables      int64  `json:"tables"` // that are finished
	TablesTotal int64  `json:"tables_total"`
	NotIncluded string `json:"not_included" fs:"type=text"` // JSON
	Problems    string `json:"problems" fs:"type=text"`     // JSON
}

func (b Backup) Schema() *schema.Schema {
	return &schema.Schema{Fields: []*schema.Field{}}
}

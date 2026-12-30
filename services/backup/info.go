package backupservice

import (
	"encoding/json"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/google/uuid"
)

// BackupInfo describes a backup. The content of uploaded files is never in one.
type BackupInfo struct {
	ID         uuid.UUID  `json:"id"`
	File       string     `json:"file"`
	State      string     `json:"state"` // running, success or failed
	Error      string     `json:"error"`
	CreatedBy  string     `json:"created_by"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`

	Size        int64 `json:"size"` // of the file, in bytes
	Rows        int64 `json:"rows"`
	Tables      int64 `json:"tables"` // that are finished
	TablesTotal int64 `json:"tables_total"`

	// NotIncluded is null until the backup is complete.
	NotIncluded *backup.NotIncluded `json:"not_included"`
	// Problems names the columns with values that the same kind of database would refuse at
	// a restore.
	Problems []*backup.Problem `json:"problems"`
}

// BackupList has the backups, the newest first.
type BackupList struct {
	Keep  int           `json:"keep"` // how many successful ones are kept
	Items []*BackupInfo `json:"items"`
}

// CreateInput is the body of a request for a new backup.
type CreateInput struct {
	Passphrase string `json:"passphrase"`
}

func describe(b *fs.Backup) *BackupInfo {
	info := &BackupInfo{
		ID: b.ID, File: b.File, State: b.State, Error: b.Error, CreatedBy: b.CreatedBy,
		StartedAt: optionalTime(b.StartedAt), FinishedAt: optionalTime(b.FinishedAt),
		Size: b.Size, Rows: b.Records, Tables: b.Tables, TablesTotal: b.TablesTotal,
	}
	if b.NotIncluded != "" {
		_ = json.Unmarshal([]byte(b.NotIncluded), &info.NotIncluded)
	}
	if b.Problems != "" {
		_ = json.Unmarshal([]byte(b.Problems), &info.Problems)
	}
	if info.Problems == nil {
		info.Problems = []*backup.Problem{}
	}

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

package schemastore

import (
	"context"
	"errors"
	"fmt"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
)

// Status compares the schemas in the database with the files. It changes nothing.
type Status struct {
	Store string `json:"store"`
	Dir   string `json:"dir"`
	Files int    `json:"files"` // the number of schema files
	// Current is nil if the database has no schemas.
	Current *VersionStatus `json:"current"`
	// Last is a later version that is not finished or has failed.
	Last *VersionStatus `json:"last,omitempty"`
	// Difference is what the files change in the schemas of the database.
	Difference Difference `json:"difference"`
	// Problem is why the schemas in the database cannot be used.
	Problem string `json:"problem,omitempty"`
}

// VersionStatus describes a version. The times are in milliseconds since 1970.
type VersionStatus struct {
	Version    int64  `json:"version"`
	State      string `json:"state"`
	Source     string `json:"source"`
	AppVersion string `json:"app_version"`
	CreatedAt  int64  `json:"created_at"`
	CreatedBy  string `json:"created_by,omitempty"`
	Error      string `json:"error,omitempty"`
	Schemas    int    `json:"schemas"`
}

// IsOK reports whether the database and the files have the same schemas and no change is
// open.
func (s *Status) IsOK() bool {
	return s.Problem == "" && s.Difference.IsEmpty() && (s.Last == nil || s.Last.State != StatePending)
}

func newVersionStatus(v *version, schemas int) *VersionStatus {
	return &VersionStatus{
		Version: v.Version, State: v.State, Source: v.Source, AppVersion: v.AppVersion,
		CreatedAt: v.CreatedAt, CreatedBy: v.CreatedBy, Error: v.Error, Schemas: schemas,
	}
}

// ReadStatus returns the status. The client is nil if the database does not exist.
func ReadStatus(ctx context.Context, client db.Client, dir string) (*Status, error) {
	files, err := ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if _, err := files.encode(); err != nil {
		return nil, err
	}
	status := &Status{Dir: dir, Files: len(files)}
	stored := Set{}

	exists := false
	if client != nil {
		if exists, err = tableExists(ctx, client); err != nil {
			return nil, err
		}
	}
	if exists {
		table := tableOf(client)
		last, err := table.last(ctx)
		if err != nil {
			return nil, err
		}
		current, err := table.current(ctx)
		if err != nil {
			return nil, err
		}
		if last != nil && (current == nil || last.Version != current.Version) {
			status.Last = newVersionStatus(last, 0)
		}
		if current != nil {
			var bad *BadVersionError
			if stored, err = table.schemas(ctx, current); errors.As(err, &bad) {
				status.Problem = bad.Error()
			} else if err != nil {
				return nil, err
			}
			status.Current = newVersionStatus(current, len(stored))
		}
	}
	status.Difference = stored.Difference(files)

	return status, nil
}

// ErrNoSchemas is the error if the database has no version of the schemas.
var ErrNoSchemas = fmt.Errorf("the database has no schemas in the table %s", fs.SchemaVersionTable)

// ReadVersion returns the schemas of a version, or of the current one for 0, with its
// number.
func ReadVersion(ctx context.Context, client db.Client, number int64) (Set, int64, error) {
	if client == nil {
		return nil, 0, ErrNoSchemas
	}
	if exists, err := tableExists(ctx, client); err != nil {
		return nil, 0, err
	} else if !exists {
		return nil, 0, ErrNoSchemas
	}

	table := tableOf(client)
	var v *version
	var err error
	if number == 0 {
		v, err = table.current(ctx)
	} else {
		v, err = table.get(ctx, number)
	}
	if err != nil {
		return nil, 0, err
	}
	if v == nil {
		if number == 0 {
			return nil, 0, ErrNoSchemas
		}
		return nil, 0, fmt.Errorf("the database has no version %d of the schemas", number)
	}
	set, err := table.schemas(ctx, v)

	return set, v.Version, err
}

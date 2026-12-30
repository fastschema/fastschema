// Package versionservice keeps the history of records. A version is stored in the transaction
// of the change, so a change is neither saved without its version nor the other way around.
package versionservice

import (
	"context"
	"slices"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/missingtable"
	"github.com/fastschema/fastschema/schema"
	activityservice "github.com/fastschema/fastschema/services/activity"
)

type AppLike interface {
	DB() db.Client
	Logger() logger.Logger
}

type VersionService struct {
	app       AppLike
	config    *fs.ContentConfig
	sensitive func(name string) bool
}

func New(app AppLike) *VersionService {
	return &VersionService{app: app, sensitive: activityservice.SensitiveNames(nil)}
}

func (vs *VersionService) store() store { return store{Client: vs.app.DB()} }

// Configure sets the limits, and the names of fields that the audit log does not store either.
func (vs *VersionService) Configure(config *fs.ContentConfig, redactFields []string) {
	vs.config, vs.sensitive = config, activityservice.SensitiveNames(redactFields)
}

// keep returns how many versions a record of the schema has at most.
func (vs *VersionService) keep(s *schema.Schema) int64 {
	if s.Versions != nil && s.Versions.Keep > 0 {
		return int64(s.Versions.Keep)
	}

	return int64(vs.config.Keep())
}

const missingTableMessage = "The versions of records need the table " + fs.ContentVersionTable + ", which does not exist yet. " +
	"Create the tables of this version of the app: run \"fastschema migration generate\" and \"fastschema migration up\""

// Error returns the answer for an error of the database, which can have the reason that the
// migrations were not applied yet.
func (vs *VersionService) Error(ctx context.Context, err error) error {
	var status *errors.Error
	if errors.As(err, &status) && status.Status != 0 {
		return err
	}

	return missingtable.Error(ctx, vs.app.DB(), err, missingTableMessage, fs.ContentVersionTable)
}

// IsReady reports whether the table for the versions exists.
func (vs *VersionService) IsReady(ctx context.Context) bool {
	return !missingtable.Is(ctx, vs.app.DB(), fs.ContentVersionTable)
}

// Stores reports whether the versions of the schema have the field.
func (vs *VersionService) Stores(s *schema.Schema, field *schema.Field) bool {
	switch {
	case field.Name == s.PrimaryKeyName(), slices.Contains(timestamps, field.Name) && !s.DisableTimestamp,
		vs.sensitive(field.Name), s.Versions.Excludes(s, field.Name):
		return false
	case field.Type.IsRelationType():
		// The other relations are a column, of this record or of the other one.
		return field.Relation != nil && field.Relation.Type.IsM2M()
	default:
		return true
	}
}

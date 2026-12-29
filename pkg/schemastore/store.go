// Package schemastore reads and writes the schemas that are not part of the code of the
// app.
package schemastore

import (
	"context"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/schema"
)

// Store has the schemas of an app. Its callers must not change the schemas at the same
// time.
type Store interface {
	// Builder returns the current schemas together with the system schemas of the types.
	Builder(ctx context.Context, systemSchemas ...any) (*schema.Builder, error)
	// Has reports whether the store has a schema with this name. A system schema is only
	// in the store if it was changed.
	Has(ctx context.Context, name string) (bool, error)
	// Read returns the JSON of a schema.
	Read(ctx context.Context, name string) ([]byte, error)
	// NewDraft returns a copy of the current schemas that can be edited.
	NewDraft(ctx context.Context, options DraftOptions) (Draft, error)
	// Changes returns the changes for the migration to the schemas of the last call of
	// Builder. They can be nil. The store adds what it needs to undo the renames of a change
	// that is rolled back, and these renames if that was not possible yet.
	Changes(changes *db.Changes) *db.Changes
	// Unfinished returns an error if a change was rolled back, but the tables may still have
	// its names. A migration finishes it.
	Unfinished() error
	// Migrated tells the store that the tables of the client match the schemas of the
	// last call of Builder.
	Migrated(ctx context.Context, client db.Client) error
	// Close ends what the store does in the background. The database must still be open.
	Close()
}

// DraftOptions describe a change.
type DraftOptions struct {
	// Backup keeps the current schemas after the change.
	Backup bool
	// CreatedBy is the ID of the user who makes the change.
	CreatedBy string
}

// Draft is a change of the schemas. Each draft needs a Commit or a Rollback.
type Draft interface {
	Save(s *schema.Schema) error
	Remove(name string) error
	// Builder returns the schemas of the draft together with the system schemas of the
	// types.
	Builder(systemSchemas ...any) (*schema.Builder, error)
	// Commit makes the schemas of the draft the current ones. The changes are what a
	// migration needs to know besides the schemas, they can be nil.
	Commit(ctx context.Context, changes *db.Changes) error
	// Rollback makes the schemas from before the draft the current ones, also after a
	// Commit. After a failed Commit it only removes what is left of the draft. The cause
	// is why the draft is not used.
	Rollback(ctx context.Context, cause error) error
}

package versionservice

import (
	"context"
	"slices"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
)

// Existing returns the texts of those values of a column that a record has. Records that
// were deleted softly do not count.
func (vs *VersionService) Existing(ctx context.Context, s *schema.Schema, column string, values []any) (map[string]bool, error) {
	client := vs.app.DB()
	found, err := stored(ctx, client, s, column, values, !client.Config().UseSoftDeletes)
	existing := make(map[string]bool, len(found))
	for _, value := range found {
		existing[RecordKey(value)] = true
	}

	return existing, err
}

// Key returns the primary key of a record as it is stored. MySQL finds a text also if its case is
// another one. Without such a record it is the given one.
func (vs *VersionService) Key(ctx context.Context, s *schema.Schema, id any) (any, error) {
	if _, isText := id.(string); !isText {
		return id, nil
	}
	found, err := stored(ctx, vs.app.DB(), s, s.PrimaryKeyName(), []any{id}, true)
	if err != nil || len(found) != 1 {
		return id, err
	}

	return found[0], nil
}

// stored returns those values of a column that a record has.
func stored(ctx context.Context, client db.Client, s *schema.Schema, column string, values []any, deleted bool) ([]any, error) {
	found := []any{}
	for chunk := range slices.Chunk(values, readSize) {
		build := sql.Dialect(client.Dialect())
		table := build.Table(s.Namespace)
		selector := build.Select(table.C(column)).From(table).Where(sql.In(table.C(column), chunk...))
		if !deleted && s.Field(entity.FieldDeletedAt) != nil {
			selector.Where(sql.IsNull(table.C(entity.FieldDeletedAt)))
		}
		records, err := entdbadapter.QueryStored(ctx, client, s, selector)
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			found = append(found, record.Get(column))
		}
	}

	return found, nil
}

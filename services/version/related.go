package versionservice

import (
	"context"
	"slices"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
)

// Existing returns the texts of those values of a column that a record has. Records that
// were deleted softly do not count.
func (vs *VersionService) Existing(ctx context.Context, s *schema.Schema, column string, values []any) (map[string]bool, error) {
	client, existing := vs.app.DB(), map[string]bool{}
	for chunk := range slices.Chunk(values, readSize) {
		build := sql.Dialect(client.Dialect())
		table := build.Table(s.Namespace)
		selector := build.Select(table.C(column)).From(table).Where(sql.In(table.C(column), chunk...))
		if client.Config().UseSoftDeletes && s.Field(entity.FieldDeletedAt) != nil {
			selector.Where(sql.IsNull(table.C(entity.FieldDeletedAt)))
		}
		records, err := entdbadapter.QueryStored(ctx, client, s, selector)
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			existing[RecordKey(record.Get(column))] = true
		}
	}

	return existing, nil
}

package versionservice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

// redactSize is how many versions are read at once. Each can have some megabytes.
const redactSize = 20

// tableOf returns the table of a schema. The history of a schema that does not exist anymore
// is found with the name of its table.
func (vs *VersionService) tableOf(ctx context.Context, name string) (string, *schema.Schema, error) {
	client := vs.app.DB()
	for _, s := range client.SchemaBuilder().Schemas() {
		if s.Name == name {
			return s.Namespace, s, nil
		}
	}

	table := sql.Dialect(client.Dialect()).Table(fs.ContentVersionTable)
	found, err := query(ctx, client, sql.Dialect(client.Dialect()).Select(table.C("id")).From(table).
		Where(sql.EQ(table.C("table_name"), name)).Limit(1))
	if err != nil {
		return "", nil, vs.Error(ctx, err)
	}
	if len(found) == 0 {
		return "", nil, fmt.Errorf("there is no schema %s, and no versions of a table with this name", name)
	}

	return name, nil, nil
}

// Redact removes a field from all versions of a schema and returns how many had it. The
// field does not need to exist anymore. Stored is true if the next versions have it again.
func (vs *VersionService) Redact(ctx context.Context, schemaName, field string) (changed int, stored bool, err error) {
	table, s, err := vs.tableOf(ctx, schemaName)
	if err != nil {
		return 0, false, err
	}
	names := []string{field}
	if s != nil {
		current := s.Field(field)
		if current != nil && current.Relation != nil && current.Relation.HasFKs() {
			names = append(names, current.Relation.SourceColumn)
		}
		stored = s.Versions != nil && slices.ContainsFunc(names, func(name string) bool {
			current := s.Field(name)
			return current != nil && vs.Stores(s, current)
		})
	}

	client, last := vs.app.DB(), uuid.Nil
	build := sql.Dialect(client.Dialect())
	for {
		versions := build.Table(fs.ContentVersionTable)
		page, err := query(ctx, client, build.Select(versions.C("id"), versions.C("data")).From(versions).
			Where(sql.And(sql.EQ(versions.C("table_name"), table), sql.GT(versions.C("id"), last))).
			OrderBy(versions.C("id")).Limit(redactSize))
		if err != nil {
			return changed, stored, vs.Error(ctx, err)
		}
		for _, version := range page {
			last = version.ID
			data, ok, err := without(version.Data, names)
			if err != nil {
				return changed, stored, fmt.Errorf("version %s: %w", version.ID, err)
			}
			if !ok {
				continue
			}
			hash := sha256.Sum256(data)
			count, err := entdbadapter.ExecStored(ctx, client, build.Update(fs.ContentVersionTable).
				Set("data", string(data)).Set("size", len(data)).Set("hash", hex.EncodeToString(hash[:])).
				Where(sql.EQ("id", version.ID)))
			if err != nil {
				return changed, stored, err
			}
			changed += count
		}
		if len(page) < redactSize {
			return changed, stored, nil
		}
	}
}

// without returns the data of a version without some fields, and false if it has none of them.
func without(data string, names []string) ([]byte, bool, error) {
	if data == "" {
		return nil, false, nil
	}
	values, err := Decode(data)
	if err != nil {
		return nil, false, err
	}
	count := len(values)
	maps.DeleteFunc(values, func(name string, _ any) bool { return slices.Contains(names, name) })
	if len(values) == count {
		return nil, false, nil
	}
	encoded, err := encode(values)

	return encoded, true, err
}

// Purge deletes all versions of a schema.
func (vs *VersionService) Purge(ctx context.Context, schemaName string) (int, error) {
	table, _, err := vs.tableOf(ctx, schemaName)
	if err != nil {
		return 0, err
	}
	count, err := remove(ctx, vs.app.DB(), func() *sql.Predicate { return sql.EQ("table_name", table) })
	if err != nil {
		return count, vs.Error(ctx, err)
	}

	return count, nil
}

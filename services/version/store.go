package versionservice

import (
	"context"
	"maps"
	"slices"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqlgraph"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

// The queries of the versions do not use the models, because hooks and the audit log must not
// see them, and because a model cannot insert several records at once.

const (
	readSize      = 500 // records or versions at once
	pruneSize     = 100 // records of a statement that looks for old versions
	maxInsertRows = 100
	maxInsertSize = 1 << 20 // bytes of data in a statement
)

// infoColumns are all but the data, which can be large.
var infoColumns = []string{
	"id", "table_name", "record_id", "number", "action", "draft", "restored_from", "actor_id", "actor_type", "size", "hash", "created_at",
}

func query(ctx context.Context, client db.Client, selector *sql.Selector) ([]*fs.ContentVersion, error) {
	s, err := client.SchemaBuilder().Schema(fs.ContentVersionSchema)
	if err != nil {
		return nil, err
	}
	rows, err := entdbadapter.QueryStored(ctx, client, s, selector)
	if err != nil {
		return nil, err
	}

	versions := make([]*fs.ContentVersion, 0, len(rows))
	for _, row := range rows {
		versions = append(versions, versionOf(row))
	}

	return versions, nil
}

func versionOf(row *entity.Entity) *fs.ContentVersion {
	v := &fs.ContentVersion{
		Table: row.GetString("table_name"), RecordID: row.GetString("record_id"), Action: row.GetString("action"),
		ActorType: row.GetString("actor_type"), Data: row.GetString("data"), Hash: row.GetString("hash"),
	}
	v.ID, _ = row.Get("id").(uuid.UUID)
	v.Number, _ = row.Get("number").(int64)
	v.Draft, _ = row.Get("draft").(bool)
	v.RestoredFrom, _ = row.Get("restored_from").(int64)
	v.Size, _ = row.Get("size").(int64)
	if actor, ok := row.Get("actor_id").(uuid.UUID); ok {
		v.ActorID = &actor
	}
	if created, ok := row.Get("created_at").(time.Time); ok {
		created = created.UTC()
		v.CreatedAt = &created
	}

	return v
}

// newest returns the newest version of each record that has one, without the data. A locking
// read also sees what was stored since a transaction of MySQL has begun.
func newest(ctx context.Context, client db.Client, table string, records []string, locking bool) (map[string]*fs.ContentVersion, error) {
	result := make(map[string]*fs.ContentVersion, len(records))
	for chunk := range slices.Chunk(records, readSize) {
		build := sql.Dialect(client.Dialect())
		versions, inner := build.Table(fs.ContentVersionTable), build.Table(fs.ContentVersionTable)
		last := build.Select(inner.C("record_id"), sql.As(sql.Max(inner.C("number")), "last_number")).From(inner).
			Where(sql.And(sql.EQ(inner.C("table_name"), table), sql.In(inner.C("record_id"), anySlice(chunk)...))).
			GroupBy(inner.C("record_id")).As("last_versions")
		columns := make([]string, 0, len(infoColumns))
		for _, column := range infoColumns {
			columns = append(columns, versions.C(column))
		}
		selector := build.Select(columns...).From(versions).Join(last).
			On(versions.C("record_id"), last.C("record_id")).
			Where(sql.And(
				sql.EQ(versions.C("table_name"), table),
				sql.ColumnsEQ(versions.C("number"), last.C("last_number")),
			))
		if locking && client.Dialect() == dialect.MySQL {
			last.ForUpdate()
			selector.ForUpdate()
		}

		found, err := query(ctx, client, selector)
		if err != nil {
			return nil, err
		}
		for _, version := range found {
			result[version.RecordID] = version
		}
	}

	return result, nil
}

func insert(ctx context.Context, client db.Client, versions []*fs.ContentVersion) error {
	statement := sql.Dialect(client.Dialect()).Insert(fs.ContentVersionTable).Columns(append(slices.Clone(infoColumns), "data")...)
	for _, v := range versions {
		statement.Values(
			v.ID, v.Table, v.RecordID, v.Number, v.Action, v.Draft, v.RestoredFrom, v.ActorID, v.ActorType, v.Size, v.Hash, *v.CreatedAt, v.Data,
		)
	}
	_, err := entdbadapter.ExecStored(ctx, client, statement)

	return err
}

func isTaken(err error) bool { return sqlgraph.IsUniqueConstraintError(err) }

// batches divides the versions into statements that every database accepts.
func batches(versions []*fs.ContentVersion) [][]*fs.ContentVersion {
	result, size := [][]*fs.ContentVersion{}, 0
	for _, version := range versions {
		last := len(result) - 1
		if last < 0 || len(result[last]) >= maxInsertRows || size+len(version.Data) > maxInsertSize {
			result, size = append(result, nil), 0
			last++
		}
		result[last] = append(result[last], version)
		size += len(version.Data)
	}

	return result
}

// remove deletes the versions that match. It reads their IDs first: on MySQL, a delete by other
// columns also locks the gap to the versions of the next record. A predicate can be used only
// once, so where makes a new one for each statement.
func remove(ctx context.Context, client db.Client, where func() *sql.Predicate) (total int, err error) {
	build := sql.Dialect(client.Dialect())
	for {
		table := build.Table(fs.ContentVersionTable)
		found, err := query(ctx, client, build.Select(table.C("id")).From(table).Where(where()).Limit(readSize))
		if err != nil || len(found) == 0 {
			return total, err
		}

		ids := make([]any, 0, len(found))
		for _, version := range found {
			ids = append(ids, version.ID)
		}
		count, err := entdbadapter.ExecStored(ctx, client, build.Delete(fs.ContentVersionTable).Where(sql.In("id", ids...)))
		if err != nil {
			return total, err
		}
		total += count
		if len(found) < readSize {
			return total, nil
		}
	}
}

// forget removes the history of records.
func forget(ctx context.Context, client db.Client, table string, records []string) error {
	for chunk := range slices.Chunk(records, readSize) {
		if _, err := remove(ctx, client, func() *sql.Predicate {
			return sql.And(sql.EQ("table_name", table), sql.In("record_id", anySlice(chunk)...))
		}); err != nil {
			return err
		}
	}

	return nil
}

// prune removes the versions up to a number for each record.
func prune(ctx context.Context, client db.Client, table string, last map[string]int64) error {
	for chunk := range slices.Chunk(slices.Collect(maps.Keys(last)), pruneSize) {
		if _, err := remove(ctx, client, func() *sql.Predicate {
			conditions := make([]*sql.Predicate, 0, len(chunk))
			for _, record := range chunk {
				conditions = append(conditions, sql.And(sql.EQ("record_id", record), sql.LTE("number", last[record])))
			}
			return sql.And(sql.EQ("table_name", table), sql.Or(conditions...))
		}); err != nil {
			return err
		}
	}

	return nil
}

func anySlice(values []string) []any {
	result := make([]any, 0, len(values))
	for _, value := range values {
		result = append(result, value)
	}

	return result
}

// recordKeys returns the texts of primary keys.
func recordKeys(ids []any) []string {
	keys := make([]string, 0, len(ids))
	for _, id := range ids {
		keys = append(keys, RecordKey(id))
	}

	return keys
}

func versionsEnabled(s *schema.Schema) bool {
	return s != nil && s.Versions != nil && s.CanHaveVersions()
}

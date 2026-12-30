package versionservice

import (
	"context"
	"slices"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/missingtable"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

// The queries of the versions do not use the models, because hooks and the audit log must not
// see them, and because a model cannot insert several records at once.

const (
	readSize      = 500 // records or versions at once
	lockSize      = 100 // the same for a locking read, see entdbadapter.LockEach
	pruneSize     = 100 // records of a statement that looks for old versions
	maxInsertRows = 100
	maxInsertSize = 1 << 20 // bytes of data in a statement
)

// infoColumns are all but the data, which can be large.
var infoColumns = []string{
	"id", "table_name", "record_id", "number", "action", "draft", "restored_from", "actor_id", "actor_type", "size", "hash", "created_at", "not_stored", "same_data",
}

// store has the versions of all records.
type store struct {
	db.Client

	// lock makes the reads of the versions of some records locking ones on MySQL. In a transaction
	// that has read something before the records were locked, a plain read does not see what was
	// stored since then. Elsewhere it is not needed.
	lock bool
}

func (st store) build() *sql.DialectBuilder { return sql.Dialect(st.Dialect()) }

func (st store) locks() bool { return st.lock && st.Dialect() == dialect.MySQL }

// each runs the query of build for some values. The predicate says that a column has one of them.
func (st store) each(
	values []any,
	build func(has func(column string) *sql.Predicate) *sql.Selector,
	run func(query sql.Querier) error,
) error {
	size := readSize
	if st.locks() {
		size = lockSize
	}
	for chunk := range slices.Chunk(values, size) {
		var query sql.Querier
		if st.locks() {
			query = entdbadapter.LockEach(chunk, func(value any) *sql.Selector {
				return build(func(column string) *sql.Predicate { return sql.EQ(column, value) })
			})
		} else {
			query = build(func(column string) *sql.Predicate { return sql.In(column, chunk...) })
		}
		if err := run(query); err != nil {
			return err
		}
	}

	return nil
}

func (st store) query(ctx context.Context, query sql.Querier) ([]*fs.ContentVersion, error) {
	s, err := st.SchemaBuilder().Schema(fs.ContentVersionSchema)
	if err != nil {
		return nil, err
	}
	rows, err := entdbadapter.QueryStored(ctx, st.Client, s, query)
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
		ActorType: row.GetString("actor_type"), Data: row.GetString("data"), Hash: row.GetString("hash"), NotStored: row.GetString("not_stored"),
	}
	v.ID, _ = row.Get("id").(uuid.UUID)
	v.Number, _ = row.Get("number").(int64)
	v.Draft, _ = row.Get("draft").(bool)
	v.SameData, _ = row.Get("same_data").(bool)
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

// newest returns the newest version of each record that has one, without the data.
func (st store) newest(ctx context.Context, table string, records []string) (map[string]*fs.ContentVersion, error) {
	result, build := make(map[string]*fs.ContentVersion, len(records)), st.build()
	err := st.each(anySlice(records), func(has func(string) *sql.Predicate) *sql.Selector {
		versions := build.Table(fs.ContentVersionTable)
		columns := make([]string, 0, len(infoColumns))
		for _, column := range infoColumns {
			columns = append(columns, versions.C(column))
		}
		selector := build.Select(columns...).From(versions)
		ofTable := sql.EQ(versions.C("table_name"), table)
		if st.locks() {
			return selector.Where(sql.And(ofTable, has(versions.C("record_id")))).OrderBy(sql.Desc(versions.C("number"))).Limit(1)
		}

		inner := build.Table(fs.ContentVersionTable)
		last := build.Select(inner.C("record_id"), sql.As(sql.Max(inner.C("number")), "last_number")).From(inner).
			Where(sql.And(sql.EQ(inner.C("table_name"), table), has(inner.C("record_id")))).
			GroupBy(inner.C("record_id")).As("last_versions")

		return selector.Join(last).On(versions.C("record_id"), last.C("record_id")).
			Where(sql.And(ofTable, sql.ColumnsEQ(versions.C("number"), last.C("last_number"))))
	}, func(query sql.Querier) error {
		found, err := st.query(ctx, query)
		for _, version := range found {
			result[version.RecordID] = version
		}
		return err
	})

	return result, err
}

// data returns the data of versions by their IDs.
func (st store) data(ctx context.Context, versions []*fs.ContentVersion) (map[uuid.UUID]string, error) {
	result := make(map[uuid.UUID]string, len(versions))
	err := st.each(idsOf(versions), func(has func(string) *sql.Predicate) *sql.Selector {
		table := st.build().Table(fs.ContentVersionTable)
		return st.build().Select(table.C("id"), table.C("data")).From(table).Where(has(table.C("id")))
	}, func(query sql.Querier) error {
		found, err := st.query(ctx, query)
		for _, version := range found {
			result[version.ID] = version.Data
		}
		return err
	})

	return result, err
}

func idsOf(versions []*fs.ContentVersion) []any {
	ids := make([]any, 0, len(versions))
	for _, version := range versions {
		ids = append(ids, version.ID)
	}

	return ids
}

func (st store) insert(ctx context.Context, versions []*fs.ContentVersion) error {
	statement := st.build().Insert(fs.ContentVersionTable).Columns(append(slices.Clone(infoColumns), "data")...)
	for _, v := range versions {
		statement.Values(
			v.ID, v.Table, v.RecordID, v.Number, v.Action, v.Draft, v.RestoredFrom, v.ActorID, v.ActorType, v.Size, v.Hash, *v.CreatedAt, v.NotStored, v.SameData, v.Data,
		)
	}
	_, err := entdbadapter.ExecStored(ctx, st.Client, statement)

	return err
}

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
func (st store) remove(ctx context.Context, where func() *sql.Predicate) (total int, err error) {
	return st.removeSelected(ctx, func() *sql.Selector {
		table := st.build().Table(fs.ContentVersionTable)
		return st.build().Select(table.C("id")).From(table).Where(where())
	})
}

func (st store) removeSelected(ctx context.Context, ids func() *sql.Selector) (total int, err error) {
	for {
		found, err := st.query(ctx, ids().Limit(readSize))
		if err != nil || len(found) == 0 {
			return total, err
		}

		count, err := st.removeVersions(ctx, found)
		if err != nil {
			return total, err
		}
		total += count
		if len(found) < readSize {
			return total, nil
		}
	}
}

func (st store) removeVersions(ctx context.Context, versions []*fs.ContentVersion) (total int, err error) {
	for chunk := range slices.Chunk(idsOf(versions), readSize) {
		count, err := entdbadapter.DeleteStored(ctx, st.Client, fs.ContentVersionTable, "id", chunk)
		if err != nil {
			return total, err
		}
		total += count
	}

	return total, nil
}

// ofRecords returns the condition for the versions of some records.
func ofRecords(table string, records []string) *sql.Predicate {
	return sql.And(sql.EQ("table_name", table), sql.In("record_id", anySlice(records)...))
}

// forget removes the history of records.
func (st store) forget(ctx context.Context, table string, records []string) error {
	if st.locks() {
		return st.each(anySlice(records), func(has func(string) *sql.Predicate) *sql.Selector {
			versions := st.build().Table(fs.ContentVersionTable)
			return st.build().Select(versions.C("id")).From(versions).
				Where(sql.And(sql.EQ(versions.C("table_name"), table), has(versions.C("record_id"))))
		}, func(query sql.Querier) error {
			found, err := st.query(ctx, query)
			if err == nil {
				_, err = st.removeVersions(ctx, found)
			}
			return err
		})
	}

	for chunk := range slices.Chunk(records, readSize) {
		if _, err := st.remove(ctx, func() *sql.Predicate { return ofRecords(table, chunk) }); err != nil {
			return err
		}
	}

	return nil
}

// prune removes all but the newest versions of each record. The numbers cannot tell how many there
// are, see fs.ContentVersion.SameData.
func (st store) prune(ctx context.Context, table string, records []string, keep int64) error {
	st.lock = false // MySQL cannot lock the rows of a window. What it does not see goes the next time.
	for chunk := range slices.Chunk(records, pruneSize) {
		if _, err := st.removeSelected(ctx, func() *sql.Selector {
			build := st.build()
			versions := build.Table(fs.ContentVersionTable)
			ranked := build.Select(versions.C("id")).From(versions).Where(ofRecords(table, chunk)).
				AppendSelectExprAs(sql.RowNumber().PartitionBy("record_id").OrderBy(sql.Desc("number")), "age").As("ranked")
			return build.Select(ranked.C("id")).From(ranked).Where(sql.GT(ranked.C("age"), keep))
		}); err != nil {
			return err
		}
	}

	return nil
}

// tableName returns the name of the table of a schema in the versions. It is the one that the
// database has, because a migration only knows this one, see entdbadapter.StoredName.
func tableName(client db.Client, s *schema.Schema) string {
	return entdbadapter.StoredName(client.Dialect(), s.Namespace)
}

// HasTable reports whether there are versions of a table.
func HasTable(ctx context.Context, client db.Client, name string) (bool, error) {
	name = entdbadapter.StoredName(client.Dialect(), name)
	st := store{Client: client}
	table := st.build().Table(fs.ContentVersionTable)
	found, err := st.query(ctx, st.build().Select(table.C("id")).From(table).Where(sql.EQ(table.C("table_name"), name)).Limit(1))
	if err != nil && missingtable.Is(ctx, client, fs.ContentVersionTable) {
		return false, nil // the migration was not applied yet
	}

	return len(found) > 0, err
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

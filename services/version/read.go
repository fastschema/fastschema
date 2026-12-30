package versionservice

import (
	"context"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
)

// The functions in this file do not check who is asking.

// Newest returns the newest version of a record without its data, or nil if there is none.
func (vs *VersionService) Newest(ctx context.Context, s *schema.Schema, id any) (*fs.ContentVersion, error) {
	key := RecordKey(id)
	versions, err := vs.store().newest(ctx, tableName(vs.app.DB(), s), []string{key})
	if err != nil {
		return nil, vs.Error(ctx, err)
	}

	return versions[key], nil
}

// List returns a page of the versions of a record without their data, the newest first, and
// the number of all of them. The limit 0 stands for no limit.
func (vs *VersionService) List(ctx context.Context, s *schema.Schema, id any, page, limit uint) ([]*fs.ContentVersion, uint, error) {
	st := vs.store()
	build := st.build()
	table := build.Table(fs.ContentVersionTable)
	ofRecord := func() *sql.Predicate {
		return sql.And(sql.EQ(table.C("table_name"), tableName(vs.app.DB(), s)), sql.EQ(table.C("record_id"), RecordKey(id)))
	}

	// The numbers can have gaps, and the oldest ones can be deleted at any time.
	rows, err := st.query(ctx, build.Select(sql.As(sql.Count("*"), "number")).From(table).Where(ofRecord()))
	if err != nil {
		return nil, 0, vs.Error(ctx, err)
	}
	selector := build.Select(infoColumns...).From(table).Where(ofRecord()).OrderBy(sql.Desc(table.C("number")))
	if limit > 0 {
		selector.Limit(int(limit)).Offset(int((page - 1) * limit))
	}
	versions, err := st.query(ctx, selector)
	if err != nil {
		return nil, 0, vs.Error(ctx, err)
	}

	return versions, uint(rows[0].Number), nil
}

// Get returns a version with its data, or nil if the record does not have it. If a later version
// with the same data has replaced it, see fs.ContentVersion.SameData, it is that one.
func (vs *VersionService) Get(ctx context.Context, s *schema.Schema, id any, number int64) (*fs.ContentVersion, error) {
	st := vs.store()
	first := func(order func(string) string, columns []string, predicate *sql.Predicate) (*fs.ContentVersion, error) {
		table := st.build().Table(fs.ContentVersionTable)
		versions, err := st.query(ctx, st.build().Select(columns...).From(table).
			Where(sql.And(ofRecords(tableName(vs.app.DB(), s), []string{RecordKey(id)}), predicate)).OrderBy(order("number")).Limit(1))
		if err != nil {
			return nil, vs.Error(ctx, err)
		}
		if len(versions) == 0 {
			return nil, nil
		}
		return versions[0], nil
	}

	version, err := first(sql.Asc, append([]string{"data"}, infoColumns...), sql.GTE("number", number))
	if err != nil || version == nil || version.Number == number {
		return version, err
	}
	if !version.SameData {
		return nil, nil
	}
	// Without an earlier version, the one with this number was too old and can have had other data.
	if earlier, err := first(sql.Desc, []string{"number"}, sql.LT("number", number)); err != nil || earlier == nil {
		return nil, err
	}

	return version, nil
}

// NotStored returns the fields that have changed in some versions of a record although versions
// do not have them, as ContentVersion.NotStored does. The first version is not one of them.
func (vs *VersionService) NotStored(ctx context.Context, s *schema.Schema, id any, first, last int64) ([]string, error) {
	st := vs.store()
	table := st.build().Table(fs.ContentVersionTable)
	versions, err := st.query(ctx, st.build().Select(table.C("not_stored")).From(table).Where(sql.And(
		ofRecords(tableName(vs.app.DB(), s), []string{RecordKey(id)}),
		sql.GT("number", first), sql.LTE("number", last), sql.NEQ("not_stored", ""),
	)))
	if err != nil {
		return nil, vs.Error(ctx, err)
	}

	keys := []string{}
	for _, version := range versions {
		if keys, err = withNames(keys, version.NotStored); err != nil {
			return nil, err
		}
	}

	return keys, nil
}

// Record is a record as it is now.
type Record struct {
	Values map[string]any // what the next version would have, by the names of the fields
	Stored *entity.Entity // all columns
}

// Current returns the record as it is in the database, or nil if there is none.
func (vs *VersionService) Current(ctx context.Context, s *schema.Schema, id any) (*Record, error) {
	snapshots, _, err := vs.newReader(vs.store(), s).snapshots(ctx, []any{id})
	if err != nil {
		return nil, err
	}
	current := snapshots[RecordKey(id)]
	if current == nil {
		return nil, nil
	}
	values, _, err := Values(s, string(current.data))

	return &Record{Values: values, Stored: current.record}, err
}

// Clear deletes all versions of a record but the newest one, which the next save needs.
func (vs *VersionService) Clear(ctx context.Context, s *schema.Schema, id any) (deleted int, err error) {
	key := RecordKey(id)
	err = db.WithTx(vs.app.DB(), ctx, func(tx db.Client) error {
		st := store{Client: tx}
		last, err := st.newest(ctx, tableName(vs.app.DB(), s), []string{key})
		if err != nil || last[key] == nil {
			return err
		}
		deleted, err = st.remove(ctx, func() *sql.Predicate {
			return sql.And(sql.EQ("table_name", tableName(vs.app.DB(), s)), sql.EQ("record_id", key), sql.LT("number", last[key].Number))
		})
		return err
	})
	if err != nil {
		return 0, vs.Error(ctx, err)
	}

	return deleted, nil
}

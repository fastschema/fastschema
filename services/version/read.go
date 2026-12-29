package versionservice

import (
	"context"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
)

// The functions in this file do not check who is asking.

// Newest returns the newest version of a record without its data, or nil if there is none.
func (vs *VersionService) Newest(ctx context.Context, s *schema.Schema, id any) (*fs.ContentVersion, error) {
	key := RecordKey(id)
	versions, err := newest(ctx, vs.app.DB(), s.Namespace, []string{key}, false)
	if err != nil {
		return nil, vs.Error(ctx, err)
	}

	return versions[key], nil
}

// List returns a page of the versions of a record without their data, the newest first, and
// the number of all of them. The limit 0 stands for no limit.
func (vs *VersionService) List(ctx context.Context, s *schema.Schema, id any, page, limit uint) ([]*fs.ContentVersion, uint, error) {
	client := vs.app.DB()
	build := sql.Dialect(client.Dialect())
	table := build.Table(fs.ContentVersionTable)
	ofRecord := func() *sql.Predicate {
		return sql.And(sql.EQ(table.C("table_name"), s.Namespace), sql.EQ(table.C("record_id"), RecordKey(id)))
	}

	// The numbers have no gaps, but the oldest ones can be deleted at any time.
	rows, err := query(ctx, client, build.Select(sql.As(sql.Count("*"), "number")).From(table).Where(ofRecord()))
	if err != nil {
		return nil, 0, vs.Error(ctx, err)
	}
	selector := build.Select(infoColumns...).From(table).Where(ofRecord()).OrderBy(sql.Desc(table.C("number")))
	if limit > 0 {
		selector.Limit(int(limit)).Offset(int((page - 1) * limit))
	}
	versions, err := query(ctx, client, selector)
	if err != nil {
		return nil, 0, vs.Error(ctx, err)
	}

	return versions, uint(rows[0].Number), nil
}

// Get returns a version with its data, or nil if the record does not have it.
func (vs *VersionService) Get(ctx context.Context, s *schema.Schema, id any, number int64) (*fs.ContentVersion, error) {
	client := vs.app.DB()
	table := sql.Dialect(client.Dialect()).Table(fs.ContentVersionTable)
	versions, err := query(ctx, client, sql.Dialect(client.Dialect()).Select(append([]string{"data"}, infoColumns...)...).From(table).Where(sql.And(
		sql.EQ(table.C("table_name"), s.Namespace),
		sql.EQ(table.C("record_id"), RecordKey(id)),
		sql.EQ(table.C("number"), number),
	)))
	if err != nil {
		return nil, vs.Error(ctx, err)
	}
	if len(versions) == 0 {
		return nil, nil
	}

	return versions[0], nil
}

// Current returns the values that the next version would have, or nil if there is no record.
func (vs *VersionService) Current(ctx context.Context, s *schema.Schema, id any) (map[string]any, error) {
	snapshots, err := vs.snapshots(ctx, vs.app.DB(), s, []any{id})
	if err != nil {
		return nil, err
	}
	current := snapshots[RecordKey(id)]
	if current == nil {
		return nil, nil
	}

	return Decode(string(current.data))
}

// Clear deletes all versions of a record but the newest one, which the next save needs.
func (vs *VersionService) Clear(ctx context.Context, s *schema.Schema, id any) (deleted int, err error) {
	key := RecordKey(id)
	err = db.WithTx(vs.app.DB(), ctx, func(tx db.Client) error {
		last, err := newest(ctx, tx, s.Namespace, []string{key}, false)
		if err != nil || last[key] == nil {
			return err
		}
		deleted, err = remove(ctx, tx, func() *sql.Predicate {
			return sql.And(sql.EQ("table_name", s.Namespace), sql.EQ("record_id", key), sql.LT("number", last[key].Number))
		})
		return err
	})
	if err != nil {
		return 0, vs.Error(ctx, err)
	}

	return deleted, nil
}

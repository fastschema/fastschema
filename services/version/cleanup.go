package versionservice

import (
	"context"
	"errors"
	"slices"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
)

const cleanupInterval = 24 * time.Hour

// StartCleanup removes old versions in the background, until the returned function is called.
func (vs *VersionService) StartCleanup() (stop func()) {
	lastErr := ""
	return utils.RunPeriodically(cleanupInterval, func(ctx context.Context) error {
		err := vs.Cleanup(ctx, time.Now())
		if err == nil {
			lastErr = ""
		} else if ctx.Err() == nil && err.Error() != lastErr {
			lastErr = err.Error()
			vs.app.Logger().Errorf("versions: old versions of records cannot be removed: %v", err)
		}
		return err
	})
}

// Cleanup deletes the versions over the limit of the age, except for the newest one of a
// record, and those of records that were deleted without the app. If a schema does not have
// versions anymore, its history stays until all of it is older than the limit. The same is true for
// a table without any record: its content can be under another name after a rename that failed.
func (vs *VersionService) Cleanup(ctx context.Context, now time.Time) error {
	client := vs.app.DB()
	enabled := utils.Filter(client.SchemaBuilder().Schemas(), versionsEnabled)
	days := vs.config.MaxAge()
	// Most apps never have versions, and before the migration there is no table.
	if len(enabled) == 0 && (days == 0 || !vs.IsReady(ctx)) {
		return nil
	}

	errs, used, tables := []error{}, []*schema.Schema{}, []any{}
	for _, s := range enabled {
		isUsed, err := hasRecords(ctx, client, s)
		if err != nil {
			errs = append(errs, err)
		}
		if err != nil || isUsed {
			tables = append(tables, tableName(client, s))
		}
		if isUsed {
			used = append(used, s)
		}
	}
	if days > 0 {
		errs = append(errs, vs.store().removeOld(ctx, tables, now.UTC().AddDate(0, 0, -days)))
	}
	for _, s := range used {
		errs = append(errs, removeOrphans(ctx, client, s))
	}

	return errors.Join(errs...)
}

// hasRecords reports whether the table of a schema has a record, also one that was deleted softly.
func hasRecords(ctx context.Context, client db.Client, s *schema.Schema) (bool, error) {
	key, build := s.PrimaryField(), sql.Dialect(client.Dialect())
	if key == nil {
		return false, nil
	}
	table := build.Table(s.Namespace)
	records, err := entdbadapter.QueryStored(ctx, client, s, build.Select(table.C(key.Name)).From(table).Limit(1))

	return len(records) > 0, err
}

func (st store) removeOld(ctx context.Context, enabled []any, before time.Time) error {
	before = before.Truncate(time.Second)
	if len(enabled) > 0 {
		if _, err := st.remove(ctx, func() *sql.Predicate {
			newer := st.build().Table(fs.ContentVersionTable).As("newer")
			versions := st.build().Table(fs.ContentVersionTable)
			return sql.And(
				sql.LT(versions.C("created_at"), before),
				sql.In(versions.C("table_name"), enabled...),
				sql.Exists(st.build().Select(newer.C("id")).From(newer).Where(sql.And(
					sql.ColumnsEQ(newer.C("table_name"), versions.C("table_name")),
					sql.ColumnsEQ(newer.C("record_id"), versions.C("record_id")),
					sql.ColumnsGT(newer.C("number"), versions.C("number")),
				))),
			)
		}); err != nil {
			return err
		}
	}

	_, err := st.remove(ctx, func() *sql.Predicate {
		old := sql.LT("created_at", before)
		if len(enabled) == 0 {
			return old
		}
		return sql.And(old, sql.NotIn("table_name", enabled...))
	})

	return err
}

// removeOrphans deletes the history of records that a foreign key or a statement has deleted.
func removeOrphans(ctx context.Context, client db.Client, s *schema.Schema) error {
	st, key, last := store{Client: client}, s.PrimaryField(), ""
	if key == nil {
		return nil
	}
	for {
		table := st.build().Table(fs.ContentVersionTable)
		page, err := st.query(ctx, st.build().Select(table.C("record_id")).Distinct().From(table).
			Where(sql.And(sql.EQ(table.C("table_name"), tableName(client, s)), sql.GT(table.C("record_id"), last))).
			OrderBy(table.C("record_id")).Limit(readSize))
		if err != nil || len(page) == 0 {
			return err
		}
		last = page[len(page)-1].RecordID

		records := make([]string, 0, len(page))
		for _, version := range page {
			records = append(records, version.RecordID)
		}
		if records, err = missing(ctx, client, s, key, records); err != nil {
			return err
		}
		if len(records) > 0 {
			// A key can be used again at any time. So the versions are read first, and only these
			// ones are deleted if there is still no record. Later ones have other IDs.
			versions, err := st.query(ctx, st.build().Select("id", "record_id").From(st.build().Table(fs.ContentVersionTable)).
				Where(ofRecords(tableName(client, s), records)))
			if err != nil {
				return err
			}
			if records, err = missing(ctx, client, s, key, records); err != nil {
				return err
			}
			versions = slices.DeleteFunc(versions, func(v *fs.ContentVersion) bool { return !slices.Contains(records, v.RecordID) })
			if _, err := st.removeVersions(ctx, versions); err != nil {
				return err
			}
		}
		if len(page) < readSize {
			return nil
		}
	}
}

// missing returns the keys that no record has, not even one that was deleted softly.
func missing(ctx context.Context, client db.Client, s *schema.Schema, key *schema.Field, records []string) ([]string, error) {
	ids, names := []any{}, []string{}
	for _, record := range records {
		// The type of the key can have changed since then.
		if id, err := Value(key, record); err == nil {
			ids, names = append(ids, id), append(names, record)
		}
	}
	found, err := stored(ctx, client, s, key.Name, ids, true)
	if err != nil {
		return nil, err
	}
	existing := recordKeys(found)

	return slices.DeleteFunc(names, func(name string) bool { return slices.Contains(existing, name) }), nil
}

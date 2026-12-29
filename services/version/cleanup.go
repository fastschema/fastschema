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
// versions anymore, its history stays until all of it is older than the limit.
func (vs *VersionService) Cleanup(ctx context.Context, now time.Time) error {
	client := vs.app.DB()
	enabled, tables := []*schema.Schema{}, []any{}
	for _, s := range client.SchemaBuilder().Schemas() {
		if versionsEnabled(s) {
			enabled, tables = append(enabled, s), append(tables, s.Namespace)
		}
	}
	days := vs.config.MaxAge()
	// Most apps never have versions, and before the migration there is no table.
	if len(enabled) == 0 && (days == 0 || !vs.IsReady(ctx)) {
		return nil
	}

	errs := []error{}
	if days > 0 {
		errs = append(errs, removeOld(ctx, client, tables, now.UTC().AddDate(0, 0, -days)))
	}
	for _, s := range enabled {
		errs = append(errs, removeOrphans(ctx, client, s))
	}

	return errors.Join(errs...)
}

func removeOld(ctx context.Context, client db.Client, enabled []any, before time.Time) error {
	before = before.Truncate(time.Second)
	if len(enabled) > 0 {
		if _, err := remove(ctx, client, func() *sql.Predicate {
			newer := sql.Dialect(client.Dialect()).Table(fs.ContentVersionTable).As("newer")
			versions := sql.Dialect(client.Dialect()).Table(fs.ContentVersionTable)
			return sql.And(
				sql.LT(versions.C("created_at"), before),
				sql.In(versions.C("table_name"), enabled...),
				sql.Exists(sql.Dialect(client.Dialect()).Select(newer.C("id")).From(newer).Where(sql.And(
					sql.ColumnsEQ(newer.C("table_name"), versions.C("table_name")),
					sql.ColumnsEQ(newer.C("record_id"), versions.C("record_id")),
					sql.ColumnsGT(newer.C("number"), versions.C("number")),
				))),
			)
		}); err != nil {
			return err
		}
	}

	_, err := remove(ctx, client, func() *sql.Predicate {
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
	build, key, last := sql.Dialect(client.Dialect()), s.PrimaryField(), ""
	if key == nil {
		return nil
	}
	for {
		versions := build.Table(fs.ContentVersionTable)
		page, err := query(ctx, client, build.Select(versions.C("record_id")).Distinct().From(versions).
			Where(sql.And(sql.EQ(versions.C("table_name"), s.Namespace), sql.GT(versions.C("record_id"), last))).
			OrderBy(versions.C("record_id")).Limit(readSize))
		if err != nil || len(page) == 0 {
			return err
		}
		last = page[len(page)-1].RecordID

		ids, names := []any{}, []string{}
		for _, version := range page {
			// The type of the key can have changed since then.
			if id, err := Value(key, version.RecordID); err == nil {
				ids, names = append(ids, id), append(names, version.RecordID)
			}
		}
		if len(ids) > 0 {
			records := build.Table(s.Namespace)
			found, err := entdbadapter.QueryStored(ctx, client, s,
				build.Select(records.C(key.Name)).From(records).Where(sql.In(records.C(key.Name), ids...)))
			if err != nil {
				return err
			}
			existing := map[string]bool{}
			for _, record := range found {
				existing[RecordKey(record.Get(key.Name))] = true
			}
			missing := slices.DeleteFunc(names, func(name string) bool { return existing[name] })
			if err := forget(ctx, client, s.Namespace, missing); err != nil {
				return err
			}
		}
		if len(page) < readSize {
			return nil
		}
	}
}

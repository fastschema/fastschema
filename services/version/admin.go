package versionservice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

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
	for _, s := range vs.app.DB().SchemaBuilder().Schemas() {
		if s.Name == name {
			return tableName(vs.app.DB(), s), s, nil
		}
	}

	hasTable, err := HasTable(ctx, vs.app.DB(), name)
	if err != nil {
		return "", nil, vs.Error(ctx, err)
	}
	if !hasTable {
		if !vs.IsReady(ctx) {
			return "", nil, vs.Error(ctx, errors.New("the table for versions does not exist"))
		}
		return "", nil, fmt.Errorf("there is no schema %s, and no versions of a table with this name", name)
	}

	return entdbadapter.StoredName(vs.app.DB().Dialect(), name), nil, nil
}

// keyPrefix marks a key of the versions for Redact, which can also be the name of another field.
const keyPrefix = "key:"

// Redacted is the result of Redact.
type Redacted struct {
	Changed int      // the versions that had the field
	Stored  bool     // the next versions have it again
	Unknown []string // the fields in the versions that the schema does not have, as names for Redact
}

// Redact removes a field from all versions of a schema. The name is the one that the field has
// now. A field that does not exist anymore has the name of Redacted.Unknown.
func (vs *VersionService) Redact(ctx context.Context, schemaName, field string) (*Redacted, error) {
	table, s, err := vs.tableOf(ctx, schemaName)
	if err != nil {
		return nil, err
	}
	key, isKey := strings.CutPrefix(field, keyPrefix)
	result, names, unknown := &Redacted{}, map[string]string{}, map[string]bool{}
	if s != nil {
		names = s.VersionFields()
		if !isKey {
			key = s.VersionKey(field)
			// Without such a field, the key is the one of a former field or of another one.
			if !s.HasField(field) {
				key = ""
			}
		}
		current := s.Field(names[key])
		result.Stored = s.Versions != nil && current != nil && vs.Stores(s, current)
	}

	st, last := vs.store(), uuid.Nil
	for {
		versions := st.build().Table(fs.ContentVersionTable)
		page, err := st.query(ctx, st.build().Select(versions.C("id"), versions.C("data")).From(versions).
			Where(sql.And(sql.EQ(versions.C("table_name"), table), sql.GT(versions.C("id"), last))).
			OrderBy(versions.C("id")).Limit(redactSize))
		if err != nil {
			return nil, vs.Error(ctx, err)
		}
		for _, version := range page {
			last = version.ID
			changed, err := st.redact(ctx, version, key, func(key string) {
				if names[key] == "" {
					unknown[keyPrefix+key] = true
				}
			})
			if err != nil {
				return nil, fmt.Errorf("version %s: %w", version.ID, err)
			}
			if changed {
				result.Changed++
			}
		}
		if len(page) < redactSize {
			result.Unknown = slices.Sorted(maps.Keys(unknown))
			return result, nil
		}
	}
}

// redact removes a key from a version, and calls the function for the other ones.
func (st store) redact(ctx context.Context, version *fs.ContentVersion, key string, other func(key string)) (bool, error) {
	if version.Data == "" {
		return false, nil
	}
	values, err := decode([]byte(version.Data))
	if err != nil {
		return false, err
	}
	_, found := values[key]
	delete(values, key)
	for key := range values {
		other(key)
	}
	if !found {
		return false, nil
	}

	data, err := encode(values)
	if err != nil {
		return false, err
	}
	hash := sha256.Sum256(data)
	count, err := entdbadapter.ExecStored(ctx, st.Client, st.build().Update(fs.ContentVersionTable).
		Set("data", string(data)).Set("size", len(data)).Set("hash", hex.EncodeToString(hash[:])).
		Where(sql.EQ("id", version.ID)))

	return count > 0, err
}

// Purge deletes all versions of a schema.
func (vs *VersionService) Purge(ctx context.Context, schemaName string) (int, error) {
	table, _, err := vs.tableOf(ctx, schemaName)
	if err != nil {
		return 0, err
	}
	count, err := vs.store().remove(ctx, func() *sql.Predicate { return sql.EQ("table_name", table) })
	if err != nil {
		return count, vs.Error(ctx, err)
	}

	return count, nil
}

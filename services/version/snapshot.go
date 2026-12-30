package versionservice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"iter"
	"math"
	"slices"
	"strconv"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

const (
	firstReadSize = 20      // records of the first group, whose size is not known
	maxReadBytes  = 4 << 20 // of the values of a group
)

var timestamps = []string{entity.FieldCreatedAt, entity.FieldUpdatedAt, entity.FieldDeletedAt}

// RecordKey returns the text of a primary key.
func RecordKey(id any) string {
	if key, ok := id.([16]byte); ok {
		return uuid.UUID(key).String()
	}

	return fmt.Sprint(id)
}

// digest tells in memory if a value has changed. It is never stored, because the value can be
// a secret.
type digest [16]byte

// snapshotState is enough to find out if a record has changed.
type snapshotState struct {
	hash string // of what a version stores
	// rest are the digests of the values that versions do not store, in the order of
	// reader.rest. Without a value it is zero.
	rest []digest
}

// snapshot is a record at a certain time.
type snapshot struct {
	snapshotState

	data   []byte         // what a version stores
	record *entity.Entity // all columns
}

// reader reads all columns and many-to-many relations of the records of a schema.
type reader struct {
	vs     *VersionService
	store  store
	schema *schema.Schema

	columns, relations []*schema.Field
	keys               map[string]string // of the fields that versions store
	rest               []*schema.Field   // the fields that can be left out
}

func (vs *VersionService) newReader(st store, s *schema.Schema) *reader {
	r := &reader{vs: vs, store: st, schema: s, keys: map[string]string{}}
	for _, field := range s.Fields {
		isRelation := field.Type.IsRelationType()
		if isRelation && (field.Relation == nil || !field.Relation.Type.IsM2M()) {
			continue // it is a column, of this record or of the other one
		}
		stores := vs.Stores(s, field)
		if stores {
			r.keys[field.Name] = s.VersionKey(field.Name)
		}
		if !stores && (field.Name == entity.FieldUpdatedAt && !s.DisableTimestamp) {
			continue // every update sets it
		}
		if isRelation {
			r.relations = append(r.relations, field)
		} else {
			r.columns = append(r.columns, field)
		}
		if !stores && field.Name != s.PrimaryKeyName() || field.Type == schema.TypeJSON {
			r.rest = append(r.rest, field)
		}
	}

	return r
}

// snapshots returns the records by the text of their primary key, as they are in the database,
// and the size of their values.
func (r *reader) snapshots(ctx context.Context, ids []any) (map[string]*snapshot, int64, error) {
	table, key := r.store.build().Table(r.schema.Namespace), r.schema.PrimaryKeyName()
	names := []string{table.C(key)}
	for _, field := range r.columns {
		if field.Name != key {
			names = append(names, table.C(field.Name))
		}
	}
	records := make([]*entity.Entity, 0, len(ids))
	if err := r.store.each(ids, func(has func(string) *sql.Predicate) *sql.Selector {
		return r.store.build().Select(names...).From(table).Where(has(table.C(key)))
	}, func(query sql.Querier) error {
		found, err := entdbadapter.QueryStored(ctx, r.store.Client, r.schema, query)
		records = append(records, found...)
		return err
	}); err != nil {
		return nil, 0, err
	}
	links := map[string]map[string][]any{} // the IDs by the relation and the record
	for _, field := range r.relations {
		found, err := entdbadapter.StoredLinks(ctx, r.store.Client, field.Relation, ids, r.store.locks())
		if err != nil {
			return nil, 0, err
		}
		links[field.Name] = map[string][]any{}
		for _, link := range found {
			record := RecordKey(link.RecordID)
			links[field.Name][record] = append(links[field.Name][record], link.TargetID)
		}
	}

	result, size := make(map[string]*snapshot, len(records)), int64(0)
	for _, record := range records {
		id := RecordKey(record.Get(key))
		snapshot, bytes, err := r.snapshot(record, func(relation string) []any { return links[relation][id] })
		if err != nil {
			return nil, 0, fmt.Errorf("record %s of %s: %w", id, r.schema.Name, err)
		}
		result[id] = snapshot
		size += bytes
	}

	return result, size, nil
}

func (r *reader) snapshot(record *entity.Entity, links func(relation string) []any) (*snapshot, int64, error) {
	data, left := make(map[string]any, len(r.keys)), map[string]any{}
	set := func(field *schema.Field, value any) {
		if key, ok := r.keys[field.Name]; ok {
			data[key] = value
		} else if value != nil {
			left[field.Name] = value
		}
	}
	for _, field := range r.columns {
		value := record.Get(field.Name)
		if field.Type == schema.TypeJSON && r.vs.hasSensitiveKey(value) {
			left[field.Name] = value // without the key, a restored value would not be the one from before
			continue
		}
		set(field, plain(value))
	}
	for _, field := range r.relations {
		if ids := links(field.Name); len(ids) > 0 {
			set(field, ids)
		} else if key, ok := r.keys[field.Name]; ok {
			data[key] = []any{}
		}
	}

	encoded, err := encode(data)
	if err != nil {
		return nil, 0, err
	}
	hash, size := sha256.Sum256(encoded), int64(len(encoded))
	result := &snapshot{
		snapshotState: snapshotState{hash: hex.EncodeToString(hash[:]), rest: make([]digest, len(r.rest))}, data: encoded, record: record,
	}
	for i, field := range r.rest {
		value, ok := left[field.Name]
		if !ok {
			continue
		}
		if encoded, err = encode(value); err != nil {
			return nil, 0, err
		}
		hash := sha256.Sum256(encoded)
		size += int64(len(encoded))
		copy(result.rest[i][:], hash[:])
	}

	return result, size, nil
}

// changes returns what ContentVersion.NotStored has for two states of a record.
func (r *reader) changes(before, after *snapshotState) []string {
	names := []string{}
	for i, field := range r.rest {
		if before.rest[i] == after.rest[i] {
			continue
		}
		name := "" // the name of a field that is left out for its name can tell something
		if r.schema.Versions.Excludes(r.schema, field.Name) {
			name = r.schema.VersionKey(field.Name)
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}

	return names
}

// inGroups divides the records so that the values of a group need little memory. The caller
// tells the size of each group, which is a hint for the next one. Known are the newest versions
// of the records that have one, as another hint.
func inGroups(ids []any, known map[string]*fs.ContentVersion) iter.Seq2[[]any, func(size int64)] {
	return func(yield func([]any, func(int64)) bool) {
		for count := firstReadSize; len(ids) > 0; {
			end, size := 0, int64(0)
			for end < min(count, len(ids)) {
				if version := known[RecordKey(ids[end])]; version != nil {
					size += version.Size
				}
				if end > 0 && size > maxReadBytes {
					break
				}
				end++
			}

			next := min(count*4, readSize)
			if !yield(ids[:end], func(size int64) {
				if average := size / int64(end); average > 0 {
					next = min(next, max(1, int(maxReadBytes/average)))
				}
			}) {
				return
			}
			ids, count = ids[end:], next
		}
	}
}

// encode sorts the keys, so that equal records have an equal hash.
func encode(value any) ([]byte, error) {
	buffer := &bytes.Buffer{}
	encoder := json.NewEncoder(buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}

	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

// plain returns a value that JSON can have, and that is the same for equal values.
func plain(value any) any {
	switch v := value.(type) {
	case time.Time:
		return v.UTC().Format(time.RFC3339Nano)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return strconv.FormatFloat(v, 'g', -1, 64)
		}
	case float32:
		if wide := float64(v); math.IsNaN(wide) || math.IsInf(wide, 0) {
			return strconv.FormatFloat(wide, 'g', -1, 32)
		}
	}

	return value
}

func (vs *VersionService) hasSensitiveKey(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if vs.sensitive(key) || vs.hasSensitiveKey(item) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, vs.hasSensitiveKey)
	}

	return false
}

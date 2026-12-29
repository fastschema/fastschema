package versionservice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

var timestamps = []string{entity.FieldCreatedAt, entity.FieldUpdatedAt, entity.FieldDeletedAt}

// RecordKey returns the text of a primary key.
func RecordKey(id any) string {
	if key, ok := id.([16]byte); ok {
		return uuid.UUID(key).String()
	}

	return fmt.Sprint(id)
}

// snapshot is a record as a version has it.
type snapshot struct {
	data []byte
	hash string
}

// snapshots returns the records by the text of their primary key, as they are in the database.
func (vs *VersionService) snapshots(ctx context.Context, client db.Client, s *schema.Schema, ids []any) (map[string]*snapshot, error) {
	columns, relations := []*schema.Field{}, []*schema.Field{}
	for _, field := range s.Fields {
		if !vs.Stores(s, field) {
			continue
		}
		if field.Type.IsRelationType() {
			relations = append(relations, field)
		} else {
			columns = append(columns, field)
		}
	}

	build := sql.Dialect(client.Dialect())
	table, key := build.Table(s.Namespace), s.PrimaryKeyName()
	names := []string{table.C(key)}
	for _, field := range columns {
		names = append(names, table.C(field.Name))
	}
	records, err := entdbadapter.QueryStored(ctx, client, s, build.Select(names...).From(table).Where(sql.In(table.C(key), ids...)))
	if err != nil {
		return nil, err
	}

	values := make(map[string]map[string]any, len(records))
	for _, record := range records {
		data := make(map[string]any, len(columns)+len(relations))
		for _, field := range columns {
			value := record.Get(field.Name)
			if field.Type == schema.TypeJSON && vs.hasSensitiveKey(value) {
				continue // without the key, a restored value would not be the one from before
			}
			data[field.Name] = plain(value)
		}
		for _, relation := range relations {
			data[relation.Name] = []any{}
		}
		values[RecordKey(record.Get(key))] = data
	}
	for _, field := range relations {
		links, err := entdbadapter.StoredLinks(ctx, client, field.Relation, ids)
		if err != nil {
			return nil, err
		}
		for _, link := range links {
			if data, ok := values[RecordKey(link.RecordID)]; ok {
				data[field.Name] = append(data[field.Name].([]any), link.TargetID)
			}
		}
	}

	result := make(map[string]*snapshot, len(values))
	for id, data := range values {
		encoded, err := encode(data)
		if err != nil {
			return nil, fmt.Errorf("record %s of %s: %w", id, s.Name, err)
		}
		hash := sha256.Sum256(encoded)
		result[id] = &snapshot{data: encoded, hash: hex.EncodeToString(hash[:])}
	}

	return result, nil
}

// encode sorts the keys, so that equal records have an equal hash.
func encode(data map[string]any) ([]byte, error) {
	buffer := &bytes.Buffer{}
	encoder := json.NewEncoder(buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(data); err != nil {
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

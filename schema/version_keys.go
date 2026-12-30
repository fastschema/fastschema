package schema

import (
	"encoding/hex"
	"maps"
	"slices"

	"github.com/fastschema/fastschema/pkg/utils"
)

// Versions have the value of a field under its key. The key is the name that the field had at
// first, and it stays if the field gets another name. A new field gets a key that no version
// has. So a new name needs no change of the stored versions, and a new field with the former
// name of another one does not get its values. Only the functions in this file know about it.

// versionField returns the name of the field that a column belongs to, which is the name of the
// relation for a foreign key.
func (s *Schema) versionField(column string) string {
	for _, field := range s.Fields {
		if field.Relation != nil && field.Relation.SourceColumn == column && field.Relation.HasFKs() {
			return field.Name
		}
	}

	return column
}

// VersionKey returns the key of a field or a column in the versions.
func (s *Schema) VersionKey(name string) string {
	name = s.versionField(name)
	if s.Versions != nil && s.Versions.Keys[name] != "" {
		return s.Versions.Keys[name]
	}

	return name
}

// VersionFields returns the names of the fields that versions can have by their keys. The name
// of a relation to a single record is the one of its column.
func (s *Schema) VersionFields() map[string]string {
	names := make(map[string]string, len(s.Fields))
	for _, field := range s.Fields {
		// The column comes after its relation or before it.
		if key := s.VersionKey(field.Name); names[key] == "" || !field.Type.IsRelationType() {
			names[key] = field.Name
		}
	}

	return names
}

// NewVersionKey gives a new field a key that no version has.
func (s *Schema) NewVersionKey(name string) {
	if s.Versions == nil {
		return
	}
	if s.Versions.Keys == nil {
		s.Versions.Keys = map[string]string{}
	}
	s.Versions.Keys[name] = name + "#" + hex.EncodeToString(utils.Must(utils.SecureRandomBytes(4)))
}

// FillVersionKeys is for a schema whose versions are turned on. If the table has versions from
// before, nobody knows if their names are the ones of today. Then a field without a key gets a
// new one, so that no field shows the values of another one. The current schema can be nil.
func (s *Schema) FillVersionKeys(hasVersions bool, current *Schema) {
	if s.Versions == nil {
		return
	}
	for _, field := range s.Fields {
		// The names of the system fields are always the same.
		isColumn := s.versionField(field.Name) != field.Name || current != nil && current.versionField(field.Name) != field.Name
		if hasVersions && !isColumn && !field.IsSystemField && s.Versions.Keys[field.Name] == "" {
			s.NewVersionKey(field.Name)
		}
	}
	maps.DeleteFunc(s.Versions.Keys, func(name, key string) bool { return name == key })
}

// NameVersionKeys writes down the keys of all fields as the current schema has them, also the ones
// that are the name of the field. See FillVersionKeys.
func (s *Schema) NameVersionKeys(current *Schema) {
	if s.Versions == nil {
		return
	}
	s.Versions.Keys = map[string]string{}
	for _, field := range s.Fields {
		if !field.IsSystemField && current.versionField(field.Name) == field.Name {
			s.Versions.Keys[field.Name] = current.VersionKey(field.Name)
		}
	}
}

// openRenames returns the renames that are not done yet, as the database decides it for the
// columns: a name that exists is not a new one, unless another rename frees it. A request that is
// sent again has renames that are done already.
func (s *Schema) openRenames(renames map[string]string) map[string]string {
	open := maps.Clone(renames)
	for count := -1; count != len(open); {
		count = len(open)
		freed := map[string]bool{}
		for _, former := range open {
			freed[former] = true
		}
		maps.DeleteFunc(open, func(name, former string) bool {
			return name == former || !s.HasField(former) || s.HasField(name) && !freed[name]
		})
	}

	return open
}

// KeepVersionKeys sets the keys for a schema that replaces the current one. The renames have the
// former names by the new ones.
func (s *Schema) KeepVersionKeys(current *Schema, renames map[string]string) {
	if s.Versions == nil {
		return
	}
	s.Versions.Keys = nil
	if current == nil || current.Versions == nil {
		return
	}

	renames = current.openRenames(renames)
	gone := map[string]bool{} // these names belong to other fields now, or to new ones
	for _, former := range renames {
		gone[former] = true
	}
	for _, field := range s.Fields {
		// A request can have the column of a relation as a field, but not know yet that it is one.
		if s.versionField(field.Name) != field.Name || current.versionField(field.Name) != field.Name {
			continue
		}
		former, renamed := renames[field.Name]
		if !renamed {
			former = field.Name
		}
		if !current.HasField(former) || !renamed && gone[former] {
			s.NewVersionKey(field.Name)
		} else if key := current.VersionKey(former); key != field.Name {
			if s.Versions.Keys == nil {
				s.Versions.Keys = map[string]string{}
			}
			s.Versions.Keys[field.Name] = key
		}
	}
}

// ForgetRemoved removes the settings of fields that the schema does not have anymore, for example
// because the schema of a relation was deleted.
func (s *Schema) ForgetRemoved() {
	if s.Versions == nil {
		return
	}

	s.Versions.Exclude = slices.DeleteFunc(s.Versions.Exclude, func(name string) bool { return s.Field(name) == nil })
	for name := range s.Versions.Keys {
		if s.Field(name) == nil {
			delete(s.Versions.Keys, name)
		}
	}
}

// invalidVersionKey returns the name of a field whose key is empty, or also the one of another
// field, and whether there is one.
func (s *Schema) invalidVersionKey() (string, bool) {
	used := map[string]bool{}
	for _, field := range s.Fields {
		if s.versionField(field.Name) != field.Name {
			continue
		}
		key, ok := s.Versions.Keys[field.Name]
		if !ok {
			key = field.Name
		}
		if key == "" || used[key] {
			return field.Name, true
		}
		used[key] = true
	}

	return "", false
}

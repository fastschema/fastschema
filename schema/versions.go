package schema

import (
	"fmt"
	"slices"
	"strings"
)

// SchemaVersions turns the history of the records of a schema on.
type SchemaVersions struct {
	// Keep is how many versions of a record are kept, with the current one. 0 is the
	// default of the app.
	Keep int `json:"keep,omitempty"`
	// Exclude are the names of fields that are never stored in a version.
	Exclude []string `json:"exclude,omitempty"`
}

// Clone returns a copy of the settings.
func (v *SchemaVersions) Clone() *SchemaVersions {
	if v == nil {
		return nil
	}

	return &SchemaVersions{Keep: v.Keep, Exclude: slices.Clone(v.Exclude)}
}

// Excludes reports whether the field of the schema is never stored in a version. The
// foreign key column of a relation belongs to its field.
func (v *SchemaVersions) Excludes(s *Schema, name string) bool {
	if v == nil || slices.Contains(v.Exclude, name) {
		return true
	}

	return slices.ContainsFunc(s.Fields, func(f *Field) bool {
		return f.Relation != nil && f.Relation.SourceColumn == name && f.Relation.HasFKs() && slices.Contains(v.Exclude, f.Name)
	})
}

// maxVersionedKey is the size of the column that has the primary key as text.
const maxVersionedKey = 255

// schemasWithoutVersions control the access to the app, or their records stand for something
// that a version cannot bring back, like the content of a file.
var schemasWithoutVersions = []string{"user", "role", "permission", "session", "file", "migration"}

// CanHaveVersions reports whether the history can be turned on. Schemas from Go code and from
// plugins can have it, although they are system schemas.
func (s *Schema) CanHaveVersions() bool {
	return !s.IsJunctionSchema && !strings.HasPrefix(s.Name, "_") && !slices.Contains(schemasWithoutVersions, s.Name)
}

func (s *Schema) validateVersions() []*FieldError {
	if s.Versions == nil {
		return nil
	}

	invalid := func(format string, args ...any) []*FieldError {
		return []*FieldError{{Code: CodeSchemaVersionsInvalid, Message: fmt.Sprintf(format, args...)}}
	}
	if !s.CanHaveVersions() {
		return invalid("schema '%s' cannot have versions", s.Name)
	}
	if s.Versions.Keep < 0 {
		return invalid("versions.keep must not be negative, 0 is the default of the app")
	}
	for _, name := range s.Versions.Exclude {
		if s.Field(name) == nil {
			return invalid("versions.exclude has the field '%s', which does not exist", name)
		}
	}
	if key := s.PrimaryField(); key != nil && key.Type.isText() && key.Size > maxVersionedKey {
		return invalid("the primary field '%s' must not be longer than %d for versions", key.Name, maxVersionedKey)
	}

	return nil
}

// ForgetExcluded removes the excluded fields that the schema does not have anymore, for
// example because the schema of a relation was deleted.
func (s *Schema) ForgetExcluded() {
	if s.Versions == nil {
		return
	}

	s.Versions.Exclude = slices.DeleteFunc(s.Versions.Exclude, func(name string) bool { return s.Field(name) == nil })
}

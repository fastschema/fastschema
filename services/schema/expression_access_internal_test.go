package schemaservice

import (
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
)

type guestContext struct{ fs.Context }

func (guestContext) User() *fs.User { return nil }

// The old name of a field says which setter it may have.
func TestExpressionAccessOfRenamedFields(t *testing.T) {
	fields := func(setters ...string) *schema.Schema {
		s := &schema.Schema{Name: "test"}
		for i := 0; i < len(setters); i += 2 {
			s.Fields = append(s.Fields, &schema.Field{Name: setters[i], Setter: setters[i+1]})
		}
		return s
	}
	renames := func(names ...string) (items []*db.RenameItem) {
		for i := 0; i < len(names); i += 2 {
			items = append(items, &db.RenameItem{From: names[i], To: names[i+1]})
		}
		return items
	}
	current := fields("a", "1", "b", "2", "c", "")

	for _, tt := range []struct {
		name    string
		updated *schema.Schema
		renames []*db.RenameItem
		allowed bool
	}{
		{"rename", fields("d", "1", "b", "2", "c", ""), renames("a", "d"), true},
		{"chain", fields("b", "1", "d", "2", "c", ""), renames("a", "b", "b", "d"), true},
		{"chain with the setters of the names", fields("b", "2", "d", "1", "c", ""), renames("a", "b", "b", "d"), false},
		{"exchange", fields("a", "2", "b", "1", "c", ""), renames("a", "b", "b", "a"), true},
		{"exchange with the setters of the names", fields("a", "1", "b", "2", "c", ""), renames("a", "b", "b", "a"), false},
		{"replace a removed field", fields("a", "", "b", "2"), renames("c", "a"), true},
		{"rename of an unknown field", fields("a", "", "b", "2", "c", ""), renames("x", "a"), false},
		{"rename of a field that stays", fields("a", "", "b", "2", "c", ""), renames("c", "a"), false},
		{"rename to an unknown field", fields("a", "", "b", "2", "c", ""), renames("a", "x"), false},
		{"empty rename", fields("a", "1"), []*db.RenameItem{nil}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := checkExpressionAccess(guestContext{}, current, tt.updated, tt.renames...)
			assert.Equal(t, tt.allowed, err == nil, "error: %v", err)
		})
	}
}

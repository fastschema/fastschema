package entdbadapter

import (
	"strings"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

// checkFieldValues returns an error if a value does not fit to the type of its field. It
// runs after the hooks, which can change the data, and before the first statement.
func (m *Mutation) checkFieldValues(e *entity.Entity) error {
	if m.client == nil {
		return nil
	}

	invalid := append(m.checkIntegers(e), m.checkReadable(e)...)
	if block := updateBlock(e, "$add"); block != nil {
		invalid = append(invalid, m.checkAmounts(block)...)
	}

	return schema.NewInputError(schema.MergeInvalidFields(nil, invalid))
}

// checkAmounts refuses $add for times and UUIDs, which have no sum with a number. The
// other types are up to the database: MySQL and SQLite add to a number in a text, for
// example, and apps can depend on it.
func (m *Mutation) checkAmounts(block *entity.Entity) (invalid []*schema.InvalidField) {
	for _, field := range m.model.schema.Fields {
		isRefused := field.Type == schema.TypeTime || field.Type == schema.TypeUUID
		if isRefused && getValue(block, field.Name).exists {
			invalid = append(invalid, field.InvalidAmount())
		}
	}

	return invalid
}

// checkReadable refuses the values that cannot be read again as the type of the field.
func (m *Mutation) checkReadable(e *entity.Entity) (invalid []*schema.InvalidField) {
	dialectName, blocks := m.client.Dialect(), []*entity.Entity{e}
	if block := updateBlock(e, "$set"); block != nil {
		blocks = append(blocks, block)
	}
	for _, field := range m.model.schema.Fields {
		if readable[field.Type] == nil {
			continue
		}
		for _, block := range blocks {
			value := getValue(block, field.Name)
			// Go code can use an SQL expression as a value.
			if _, isSQL := value.value.(sql.Querier); !value.exists || isSQL || isReadable(dialectName, field, value.value) {
				continue
			}
			if id, ok := looseUUID(field, value.value); ok {
				block.Set(field.Name, id)
				continue
			}
			// The rules have their own error. They do not check the result of a setter.
			if field.Setter == "" && len(field.CheckValue(value.value)) > 0 {
				continue
			}
			invalid = append(invalid, field.InvalidValue())
		}
	}

	return invalid
}

// looseUUID returns the UUID of a text with other hyphens than usual, or none. MariaDB can
// store it, but MySQL and SQLite would not return a UUID.
func looseUUID(field *schema.Field, value any) (id uuid.UUID, ok bool) {
	text, isText := value.(string)
	digits := strings.ReplaceAll(text, "-", "")
	if field.Type != schema.TypeUUID || !isText || len(digits) != 32 {
		return id, false
	}
	id, err := uuid.Parse(digits)

	return id, err == nil
}

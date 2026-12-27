package openapi

import (
	"strings"

	"github.com/fastschema/fastschema/schema"
	"github.com/ogen-go/ogen"
)

// addFieldRules adds the rules for the values of a field to its schema.
func addFieldRules(s *ogen.Schema, field *schema.Field) {
	rules := field.Validation
	if rules == nil {
		return
	}

	s.MinLength = length(rules.MinLength)
	s.MaxLength = length(rules.MaxLength)
	s.Pattern = rules.Pattern
	if rules.NotEmpty && (s.MinLength == nil || *s.MinLength == 0) {
		one := uint64(1)
		s.MinLength = &one
	}

	// Unsigned types already have the minimum 0.
	if rules.Min != "" && (!field.Type.IsUnsignedInteger() || !strings.HasPrefix(rules.Min.String(), "-")) {
		s.Minimum = ogen.Num(rules.Min)
	}
	if rules.Max != "" {
		s.Maximum = ogen.Num(rules.Max)
	}
}

func length(value *int) *uint64 {
	if value == nil {
		return nil
	}

	converted := uint64(max(*value, 0))
	return &converted
}

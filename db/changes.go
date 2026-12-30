package db

import (
	"fmt"
	"strings"
)

// DescribeRenames lists the renames by the new names, for a message about tables that may
// still have them.
func DescribeRenames(renames []*RenameItem) string {
	parts := []string{}
	for _, rename := range renames {
		if rename.Type == "table" {
			parts = append(parts, fmt.Sprintf("table %s (before: %s)", rename.To, rename.From))
		} else {
			parts = append(parts, fmt.Sprintf("column %s of %s (before: %s)", rename.To, rename.SchemaNamespace, rename.From))
		}
	}

	return strings.Join(parts, ", ")
}

package schema

import "maps"

// TakesName reports whether the renames of a change give the name of a field, which none of them
// frees, to another one. Its column is set aside then. If the first field of the renames does not
// exist anymore, the request is sent again after a success. The same is possible if both fields
// exist before and after the change. The renames have the former names by the new ones, and the
// functions return the fields from before and after the change, or their columns.
func TakesName(name string, renames map[string]string, before, after func(name string) *Field) bool {
	first := name
	for range renames {
		if former, ok := renames[first]; ok {
			first = former
		}
	}
	if first == name || before(first) == nil || after(name) == nil {
		return false
	}

	return before(name) == nil || after(first) == nil && !before(name).IsSystemField
}

// openRenames returns the renames that the database does for a change from the current schema: a
// name that exists is not a new one, unless another rename frees it or the field with this name is
// replaced.
func (s *Schema) openRenames(current *Schema, renames map[string]string) map[string]string {
	open, asked := maps.Clone(renames), map[string]bool{}
	for _, former := range renames {
		asked[former] = true
	}
	for count := -1; count != len(open); {
		count = len(open)
		freed := map[string]bool{}
		for _, former := range open {
			freed[former] = true
		}
		maps.DeleteFunc(open, func(name, former string) bool {
			isTaken := !asked[name] && TakesName(name, renames, current.Field, s.Field)
			return name == former || !current.HasField(former) || current.HasField(name) && !freed[name] && !isTaken
		})
	}

	return open
}

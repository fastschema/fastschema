package plugins

import (
	"maps"
	"reflect"
	"slices"

	"github.com/fastschema/qjs"
)

// plainResult replaces the copies of Go values in the result of a script, such as
// {...record, extra: 1}. A copy has the methods of the value, which are not a part of
// the result. A record has nothing else in JavaScript, so its copy gets its fields.
func plainResult(result any, source *qjs.Value) any {
	if !hasMethods(result) {
		return result
	}

	switch value := result.(type) {
	case []any:
		for i, item := range value {
			value[i] = plainProperty(item, source.GetPropertyIndex(int64(i)))
		}
	case map[string]any:
		return plainObject(value, source)
	}

	return result
}

func plainProperty(value any, source *qjs.Value) any {
	defer source.Free()
	return plainResult(value, source)
}

// plainObject goes through the properties in their order in the script: of two values
// with the same name, the last one counts.
func plainObject(object map[string]any, source *qjs.Value) map[string]any {
	names, err := source.GetOwnPropertyNames()
	if err != nil {
		names = slices.Sorted(maps.Keys(object))
	}

	fields, _ := object["ToMap"].(func() map[string]any)
	plain := make(map[string]any, len(object))
	for _, name := range names {
		value, ok := object[name]
		if !ok {
			continue
		}

		if isFunc(value) {
			// The first method is where the script copied the record.
			if fields != nil {
				maps.Copy(plain, fields())
				fields = nil
			}
			continue
		}

		plain[name] = plainProperty(value, source.GetPropertyStr(name))
	}

	return plain
}

// hasMethods returns whether a value of a script contains functions of Go.
func hasMethods(value any) bool {
	switch value := value.(type) {
	case []any:
		return slices.ContainsFunc(value, hasMethods)
	case map[string]any:
		for _, item := range value {
			if isFunc(item) || hasMethods(item) {
				return true
			}
		}
	}

	return false
}

func isFunc(value any) bool {
	return value != nil && reflect.TypeOf(value).Kind() == reflect.Func
}

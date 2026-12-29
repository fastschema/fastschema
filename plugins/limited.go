package plugins

import (
	"context"
	"database/sql"
	"reflect"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
)

// limiter makes the values that a plugin with restricted files gets from Go. A script can
// use all exported methods and fields of a Go object, so it only gets the types of this
// package, which have the documented methods, and data. An object with a new method, or of
// an unknown type, is data without functions.
//
// The types have no exported and no embedded fields, because a script would see them.
type limiter struct{ plugin *Plugin }

// limit returns the value for a script.
func (l *limiter) limit(value any) (any, error) {
	return (&plainCopy{special: l.object}).copy(value)
}

func (l *limiter) object(value any) (any, bool) {
	switch value := value.(type) {
	case *limitedEntity, *limitedRequest, *limitedContext, *limitedLogger, *limitedResult, *Resource:
		return value, true
	case *entity.Entity:
		return l.entity(value), true
	case []*entity.Entity:
		return l.entities(value), true // unlimited needs the type for the database
	case fs.Context:
		return &limitedRequest{limitedContext{value, l}, value}, true
	case context.Context:
		return &limitedContext{value, l}, true
	case logger.Logger:
		return &limitedLogger{value}, true
	case sql.Result:
		return &limitedResult{value}, true
	case *fs.Resource:
		return NewResource(value, l.plugin), true
	case error:
		return value, true // a script only gets the text of an error
	}

	return nil, false
}

func (l *limiter) entity(value *entity.Entity) *limitedEntity {
	if value == nil {
		return nil
	}

	return &limitedEntity{value, l}
}

func (l *limiter) entities(values []*entity.Entity) []*limitedEntity {
	if values == nil {
		return nil
	}

	limited := make([]*limitedEntity, len(values))
	for i, value := range values {
		limited[i] = l.entity(value)
	}

	return limited
}

// args returns the arguments for a function of the plugin.
func (l *limiter) args(args []any) ([]any, error) {
	limited := make([]any, len(args))
	for i, arg := range args {
		var err error
		if limited[i], err = l.limit(arg); err != nil {
			return nil, err
		}
	}

	return limited, nil
}

// unlimited returns the Go value for a value of a script. It replaces the objects in lists
// and maps, which qjs has just made, in place.
func unlimited(value any) any {
	switch value := value.(type) {
	case *limitedEntity:
		if value == nil {
			return nil
		}
		return value.source
	case *limitedRequest:
		return value.request
	case *limitedContext:
		return value.source
	case *limitedLogger:
		return value.source
	case []*limitedEntity:
		if value == nil {
			return nil
		}
		records := make([]*entity.Entity, len(value))
		for i, record := range value {
			if record != nil {
				records[i] = record.source
			}
		}
		return records
	case []any:
		unlimitedList(value)
	case map[string]any:
		unlimitedMap(value)
	default:
		return unlimitedStruct(value)
	}

	return value
}

func unlimitedList(values []any) []any {
	for i, value := range values {
		values[i] = unlimited(value)
	}

	return values
}

func unlimitedMap(values map[string]any) map[string]any {
	for name, value := range values {
		values[name] = unlimited(value)
	}

	return values
}

// unlimitedStruct replaces the objects in a copy of plainCopy, whose type has no name. The
// result has lists of entities again, so its type can be another one.
func unlimitedStruct(value any) any {
	source := reflect.ValueOf(value)
	if !source.IsValid() || source.Kind() != reflect.Struct || source.Type().Name() != "" {
		return value
	}

	fields := make([]reflect.StructField, source.NumField())
	for i := range fields {
		fields[i] = source.Type().Field(i)
		if fields[i].Type == reflect.TypeFor[[]*limitedEntity]() {
			fields[i].Type = reflect.TypeFor[[]*entity.Entity]()
		}
	}
	result := reflect.New(reflect.StructOf(fields)).Elem()
	for i, field := range fields {
		item := source.Field(i)
		if isPlain(field.Type) {
			result.Field(i).Set(item)
		} else if object := unlimited(item.Interface()); object != nil {
			result.Field(i).Set(reflect.ValueOf(object))
		}
	}

	return result.Interface()
}

func unlimitedContext(ctx context.Context) context.Context {
	if original, ok := unlimited(ctx).(context.Context); ok {
		return original
	}

	return ctx
}

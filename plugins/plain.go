package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/logger"
)

// maxPlainDepth is how deep plain data can be nested.
const maxPlainDepth = 1000

var errRecursiveValue = errors.New("the value contains itself, so a plugin can not get it")

// plainCopy copies a Go value for a script. The copy has the same data, but no methods and
// no functions, whatever the type of the value is. The objects that a script can use are
// made by special, which returns false for all other values.
type plainCopy struct {
	special func(value any) (any, bool)
	parents []uintptr // the pointers around the value
	err     error
}

// plainStruct is the type for the copies of a type of struct. It has no methods, and the
// JSON of a copy is the one of the original.
type plainStruct struct {
	rtype  reflect.Type
	fields [][]int // of the original, for each field of rtype
}

var plainStructs sync.Map // reflect.Type to *plainStruct

var (
	anyType  = reflect.TypeFor[any]()
	timeType = reflect.TypeFor[time.Time]()
)

func (p *plainCopy) copy(value any) (any, error) {
	result := p.value(reflect.ValueOf(value))
	if p.err != nil {
		return nil, p.err
	}

	return result, nil
}

func (p *plainCopy) value(value reflect.Value) any {
	if !value.IsValid() || p.err != nil {
		return nil
	}

	switch value.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		if value.IsNil() {
			return nil
		}
	}
	if isPlain(value.Type()) {
		return value.Interface()
	}
	if value.Kind() == reflect.Interface {
		return p.value(value.Elem())
	}
	if object, ok := p.special(value.Interface()); ok {
		return object
	}

	pointer := uintptr(0)
	if kind := value.Kind(); kind == reflect.Pointer || kind == reflect.Map {
		pointer = value.Pointer()
	}
	if len(p.parents) > maxPlainDepth || pointer != 0 && slices.Contains(p.parents, pointer) {
		p.err = errRecursiveValue
		return nil
	}
	p.parents = append(p.parents, pointer)
	defer func() { p.parents = p.parents[:len(p.parents)-1] }()

	switch value.Kind() {
	case reflect.Pointer:
		return p.value(value.Elem())
	case reflect.Struct:
		return p.structure(value)
	case reflect.Slice, reflect.Array:
		items := make([]any, value.Len())
		for i := range items {
			items[i] = p.value(value.Index(i))
		}
		return items
	case reflect.Map:
		entries := make(map[string]any, value.Len())
		for _, key := range value.MapKeys() {
			entries[fmt.Sprint(key.Interface())] = p.value(value.MapIndex(key))
		}
		return entries
	default: // functions and channels
		return nil
	}
}

func (p *plainCopy) structure(value reflect.Value) any {
	plain := plainStructOf(value.Type())
	result := reflect.New(plain.rtype).Elem()
	for i, index := range plain.fields {
		field, err := value.FieldByIndexErr(index)
		if err != nil {
			continue // of an embedded pointer that is nil
		}
		if item := p.value(field); item != nil {
			result.Field(i).Set(reflect.ValueOf(item))
		}
	}

	return result.Interface()
}

// isPlain returns whether a script gets only data of all values of the type.
func isPlain(rtype reflect.Type) bool {
	switch rtype.Kind() {
	case reflect.Bool, reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128:
		return true
	case reflect.Slice, reflect.Array:
		return isPlain(rtype.Elem())
	case reflect.Pointer:
		return rtype.Elem() == timeType || rtype.Elem().Kind() != reflect.Struct && isPlain(rtype.Elem())
	default:
		return rtype == timeType
	}
}

func plainStructOf(rtype reflect.Type) *plainStruct {
	if plain, ok := plainStructs.Load(rtype); ok {
		return plain.(*plainStruct)
	}

	names, fields := []string{}, map[string]reflect.StructField{}
	collectFields(rtype, nil, nil, &names, fields)

	plain, types := &plainStruct{}, make([]reflect.StructField, 0, len(names))
	for i, name := range names {
		field := fields[name]
		_, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		types = append(types, reflect.StructField{
			Name: "F" + strconv.Itoa(i),
			Type: plainType(field.Type),
			Tag:  reflect.StructTag("json:" + strconv.Quote(strings.TrimSuffix(name+","+options, ","))),
		})
		plain.fields = append(plain.fields, field.Index)
	}
	plain.rtype = reflect.StructOf(types)
	actual, _ := plainStructs.LoadOrStore(rtype, plain)

	return actual.(*plainStruct)
}

// collectFields finds the fields of a struct by their names in a script. Those of embedded
// structs come first, and are replaced by others with the same name.
func collectFields(
	rtype reflect.Type,
	index []int,
	parents []reflect.Type,
	names *[]string,
	fields map[string]reflect.StructField,
) {
	parents = slices.Concat(parents, []reflect.Type{rtype})
	add := func(field reflect.StructField, name string) {
		if _, ok := fields[name]; !ok {
			*names = append(*names, name)
		}
		fields[name] = field
	}

	for _, embedded := range []bool{true, false} {
		for i := range rtype.NumField() {
			field := rtype.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if field.Anonymous != embedded || !field.IsExported() || name == "-" {
				continue
			}

			field.Index = slices.Concat(index, []int{i})
			inner := field.Type
			if inner.Kind() == reflect.Pointer {
				inner = inner.Elem()
			}
			if embedded && inner.Kind() == reflect.Struct && !isPlain(inner) {
				if !slices.Contains(parents, inner) {
					collectFields(inner, field.Index, parents, names, fields)
				}
				continue
			}

			if name == "" || embedded {
				name = field.Name
			}
			add(field, name)
		}
	}
}

// objectTypes are the interfaces whose values stay objects, see limiter.object.
var objectTypes = []reflect.Type{
	reflect.TypeFor[error](), reflect.TypeFor[context.Context](), reflect.TypeFor[logger.Logger](), reflect.TypeFor[sql.Result](),
}

// plainType is the type of a field that has the copy of a value of the given type.
func plainType(rtype reflect.Type) reflect.Type {
	if isPlain(rtype) {
		return rtype
	}
	if rtype == reflect.TypeFor[[]*entity.Entity]() {
		return reflect.TypeFor[[]*limitedEntity]()
	}
	if slices.ContainsFunc(objectTypes, rtype.Implements) {
		return anyType
	}

	switch rtype.Kind() {
	case reflect.Slice:
		return reflect.TypeFor[[]any]()
	case reflect.Map:
		return reflect.TypeFor[map[string]any]()
	default:
		return anyType
	}
}

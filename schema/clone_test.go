package schema

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
)

// fill sets every exported field to a value that is not zero.
func fill(v reflect.Value, depth int) {
	switch v.Kind() {
	case reflect.Pointer:
		if depth > 0 {
			v.Set(reflect.New(v.Type().Elem()))
			fill(v.Elem(), depth-1)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() && v.Type().Field(i).Tag.Get("json") != "-" {
				fill(v.Field(i), depth)
			}
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0), depth)
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	case reflect.Interface:
		if v.NumMethod() == 0 {
			v.Set(reflect.ValueOf("x"))
		}
	}
}

// Schemas are saved from a clone, so a property that is not cloned gets lost.
func TestCloneKeepsAllProperties(t *testing.T) {
	s := &Schema{}
	fill(reflect.ValueOf(s).Elem(), 4)
	assertSameProperties(t, "schema", reflect.ValueOf(s).Elem(), reflect.ValueOf(s.Clone()).Elem())
}

func assertSameProperties(t *testing.T, path string, want, got reflect.Value) {
	t.Helper()
	switch want.Kind() {
	case reflect.Pointer:
		if want.IsNil() {
			return
		}
		if assert.False(t, got.IsNil(), path) {
			assertSameProperties(t, path, want.Elem(), got.Elem())
		}
	case reflect.Struct:
		for i := range want.NumField() {
			field := want.Type().Field(i)
			if field.IsExported() && field.Tag.Get("json") != "-" {
				assertSameProperties(t, path+"."+field.Name, want.Field(i), got.Field(i))
			}
		}
	case reflect.Slice:
		if assert.Equal(t, want.Len(), got.Len(), path) {
			for i := range want.Len() {
				assertSameProperties(t, path, want.Index(i), got.Index(i))
			}
		}
	default:
		assert.Equal(t, want.Interface(), got.Interface(), path)
	}
}

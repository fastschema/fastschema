package db_test

import (
	"reflect"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Reloading the schemas uses a clone of the config, so a field that is not
// copied silently changes back to its default.
func TestConfigCloneCopiesAllFields(t *testing.T) {
	config := &db.Config{}
	value := reflect.ValueOf(config).Elem()
	for i := range value.NumField() {
		switch field := value.Field(i); field.Kind() {
		case reflect.String:
			field.SetString("value")
		case reflect.Bool:
			field.SetBool(true)
		case reflect.Int:
			field.SetInt(7)
		case reflect.Func:
			field.Set(reflect.ValueOf(func() *db.Hooks { return nil }))
		case reflect.Interface:
			field.Set(reflect.ValueOf(logger.CreateMockLogger()))
		default:
			require.Fail(t, "set a value for the field", value.Type().Field(i).Name)
		}
	}

	clone := reflect.ValueOf(config.Clone()).Elem()
	for i := range clone.NumField() {
		assert.False(t, clone.Field(i).IsZero(), "%s is not copied", clone.Type().Field(i).Name)
	}
}

func TestHooksCloneCopiesAllHooks(t *testing.T) {
	hooks := &db.Hooks{}
	value := reflect.ValueOf(hooks).Elem()
	for i := range value.NumField() {
		value.Field(i).Set(reflect.MakeSlice(value.Field(i).Type(), 1, 1))
	}

	clone := reflect.ValueOf(hooks.Clone()).Elem()
	for i := range clone.NumField() {
		assert.Equal(t, 1, clone.Field(i).Len(), "%s is not copied", clone.Type().Field(i).Name)
	}
}

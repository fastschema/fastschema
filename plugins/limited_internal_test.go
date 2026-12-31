package plugins

import (
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// limitedTypes are the types that a plugin with restricted files gets, with their methods.
// What a method returns must be data, one of these types or a value of limiter.limit. A
// method that takes the path of a file, or that returns something that can open, read or
// write one, does not belong here.
var limitedTypes = map[reflect.Type]string{
	reflect.TypeFor[*limitedContext](): "Deadline Done Err User Value",
	reflect.TypeFor[*limitedRequest](): "Arg ArgInt Args AuthToken Deadline Done Err Files Local Logger Next Payload Redirect Resource " +
		"Result TraceID User Value",
	reflect.TypeFor[*limitedEntity]():  "Get Set ToJSON ToMap",
	reflect.TypeFor[*limitedResult]():  "LastInsertId RowsAffected",
	reflect.TypeFor[*limitedLogger]():  "DPanic Debug Error Errorf Fatal Info Infof Panic Warn WithContext",
	reflect.TypeFor[*limitedDB]():      "Builder Commit Create Exec Query Rollback Tx",
	reflect.TypeFor[*limitedBuilder](): "Count Create Delete First Get Limit Offset Only Select Update Where",
	reflect.TypeFor[*Resource]():       "Add Find Group",
	reflect.TypeFor[*Files]():          "Thumbnail URL",
	reflect.TypeFor[*Mailer]():         "Send",
	reflect.TypeFor[*AppConfig](): "AddJob AddSchemas OnPostDBCreate OnPostDBDelete OnPostDBExec OnPostDBQuery OnPostDBUpdate OnPostResolve " +
		"OnPreDBCreate OnPreDBDelete OnPreDBExec OnPreDBQuery OnPreDBUpdate OnPreResolve OnPreUserRegister Set",
}

func TestLimitedTypes(t *testing.T) {
	for rtype, want := range limitedTypes {
		names := []string{}
		for i := range rtype.NumMethod() {
			method := rtype.Method(i)
			names = append(names, method.Name)
			for j := range method.Type.NumOut() {
				assert.True(t, isLimitedType(method.Type.Out(j)), "%s.%s returns %s", rtype, method.Name, method.Type.Out(j))
			}
		}
		assert.Equal(t, strings.Fields(want), names, "%s has other methods", rtype)

		for i := range rtype.Elem().NumField() {
			field := rtype.Elem().Field(i)
			assert.False(t, field.IsExported() || field.Anonymous, "a script can see %s.%s", rtype, field.Name)
		}
	}
}

func isLimitedType(rtype reflect.Type) bool {
	if _, ok := limitedTypes[rtype]; ok || isPlain(rtype) || rtype == anyType || rtype == reflect.TypeFor[error]() {
		return true
	}

	switch rtype.Kind() {
	case reflect.Slice, reflect.Map:
		return isLimitedType(rtype.Elem())
	case reflect.Chan:
		return rtype == reflect.TypeFor[<-chan struct{}]()
	default:
		return false
	}
}

// A result of any must go through limiter.limit, which leaves nothing else than data and the
// types above.
func TestLimitedValues(t *testing.T) {
	limits := &limiter{}
	for _, value := range []any{limits, *limits, &limits, reflect.ValueOf(limits), []any{limits}, map[string]any{"a": limits},
		func() {}, make(chan int), struct{ Inner any }{limits}, limitedTypes, &plainCopy{special: limits.object}} {
		limited, err := limits.limit(value)
		assert.NoError(t, err)
		assertLimited(t, reflect.ValueOf(limited))
	}

	for rtype := range limitedTypes {
		if value := reflect.New(rtype.Elem()).Interface(); !slices.Contains([]string{"limitedDB", "limitedBuilder", "Files", "Mailer", "AppConfig"}, rtype.Elem().Name()) {
			limited, err := limits.limit(value)
			assert.NoError(t, err)
			assert.Same(t, value, limited, "a limited value stays the same")
		}
	}

	recursive := map[string]any{}
	recursive["self"] = []any{recursive}
	_, err := limits.limit(recursive)
	assert.ErrorIs(t, err, errRecursiveValue)
	list := []any{nil}
	list[0] = list
	_, err = limits.limit(list)
	assert.ErrorIs(t, err, errRecursiveValue)
}

type manyErrors []error

func (manyErrors) Error() string { return "many" }

type errorMap map[string]error

func (errorMap) Error() string { return "map" }

// A copy keeps the types that an object of limiter.object has.
func TestPlainCopyOfObjects(t *testing.T) {
	limits := &limiter{}
	record := entity.New().Set("name", "a")
	many, named := manyErrors{errors.New("a")}, errorMap{"a": errors.New("b")}
	limited, err := limits.limit(struct {
		Records []*entity.Entity `json:"records"`
		None    []*entity.Entity `json:"none,omitempty"`
		Many    manyErrors       `json:"many"`
		Named   errorMap         `json:"named"`
		Nothing manyErrors       `json:"nothing"`
	}{Records: []*entity.Entity{record, nil}, Many: many, Named: named})
	require.NoError(t, err)

	value := reflect.ValueOf(limited)
	assert.Equal(t, []*limitedEntity{{record, limits}, nil}, value.Field(0).Interface())
	assert.Equal(t, many, value.Field(2).Interface())
	assert.Equal(t, named, value.Field(3).Interface())
	assert.Nil(t, value.Field(4).Interface())
	assert.Equal(t, []*entity.Entity{record, nil}, reflect.ValueOf(unlimited(limited)).Field(0).Interface())

	limited, err = limits.limit(map[string]any{"records": []*entity.Entity{record}})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"records": []*entity.Entity{record}}, unlimited(limited))
}

type uploadRequest struct {
	fs.Context
	files []*fs.File
}

func (r uploadRequest) Files() ([]*fs.File, error) { return r.files, nil }

type uploadReader struct {
	io.Reader
	closed int
}

func (r *uploadReader) Close() error { r.closed++; return nil }

func TestLimitedRequestClosesFiles(t *testing.T) {
	readers := []*uploadReader{{}, {}}
	limited, err := (&limiter{}).limit(uploadRequest{files: []*fs.File{{Name: "a", Reader: readers[0]}, {Name: "b", Reader: readers[1]}}})
	require.NoError(t, err)
	files, err := limited.(*limitedRequest).Files()
	require.NoError(t, err)
	assert.Len(t, files, 2)
	assert.Equal(t, []int{1, 1}, []int{readers[0].closed, readers[1].closed})
}

func assertLimited(t *testing.T, value reflect.Value) {
	t.Helper()
	if !value.IsValid() || isPlain(value.Type()) {
		return
	}
	if _, ok := limitedTypes[value.Type()]; ok {
		return
	}

	switch value.Kind() {
	case reflect.Interface:
		assertLimited(t, value.Elem())
	case reflect.Slice:
		for i := range value.Len() {
			assertLimited(t, value.Index(i))
		}
	case reflect.Map:
		for _, key := range value.MapKeys() {
			assertLimited(t, value.MapIndex(key))
		}
	case reflect.Struct:
		assert.Empty(t, value.Type().Name())
		assert.Zero(t, reflect.PointerTo(value.Type()).NumMethod())
		for i := range value.NumField() {
			assertLimited(t, value.Field(i))
		}
	default:
		t.Errorf("a script gets %s", value.Type())
	}
}

type plainInner struct {
	Name   string `json:"name"`
	Hidden string `json:"-"`
	Kept   string
}

func (plainInner) Method() {}

type plainOuter struct {
	*plainOuter
	plainInner
	PlainInner2

	Name    string            `json:"name,omitempty"`
	Empty   string            `json:"empty,omitempty"`
	List    []*plainInner     `json:"list,omitempty"`
	Texts   map[string]string `json:"texts"`
	Missing *plainInner       `json:"missing"`
	Run     func()            `json:"run"`
	Second  string            `json:"More"` // replaces the embedded one
}

type PlainInner2 struct {
	Other int
	More  int
}

func TestPlainCopy(t *testing.T) {
	limits := &limiter{}
	value, err := limits.limit(&plainOuter{
		Name: "outer", List: []*plainInner{{Name: "a", Hidden: "b", Kept: "c"}, nil}, Texts: map[string]string{"x": "y"},
		PlainInner2: PlainInner2{Other: 2, More: 3}, Second: "second",
	})
	assert.NoError(t, err)
	text := reflect.ValueOf(value)
	names := []string{}
	for i := range text.NumField() {
		names = append(names, string(text.Type().Field(i).Tag))
	}
	slices.Sort(names)
	assert.Equal(t, []string{
		`json:"More"`, `json:"Other"`, `json:"empty,omitempty"`, `json:"list,omitempty"`, `json:"missing"`, `json:"name,omitempty"`, `json:"run"`, `json:"texts"`,
	}, names)
	encoded, err := json.Marshal(value)
	assert.NoError(t, err)
	assert.JSONEq(t, `{"name":"outer","Other":2,"More":"second","list":[{"name":"a","Kept":"c"},null],"texts":{"x":"y"},"missing":null,"run":null}`, string(encoded))
}

package backup

import (
	"math"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValues(t *testing.T) {
	const id = "00112233-4455-6677-8899-aabbccddeeff"
	at := time.Date(2024, 2, 29, 23, 59, 58, 123456789, time.FixedZone("", 3600))
	for name, tt := range map[string]struct {
		dialect string
		field   schema.FieldType
		stored  any
		line    string
		want    any
		special bool
	}{
		"null":                 {dialect.SQLite, schema.TypeString, nil, `null`, nil, false},
		"bool":                 {dialect.Postgres, schema.TypeBool, true, `true`, true, false},
		"bool as number":       {dialect.MySQL, schema.TypeBool, int64(0), `false`, false, false},
		"bool that is 2":       {dialect.SQLite, schema.TypeBool, int64(2), `{"int":"2"}`, int64(2), true},
		"smallest integer":     {dialect.SQLite, schema.TypeInt64, int64(math.MinInt64), `-9223372036854775808`, int64(math.MinInt64), false},
		"largest integer":      {dialect.MySQL, schema.TypeUint64, uint64(math.MaxUint64), `18446744073709551615`, uint64(math.MaxUint64), false},
		"largest as text":      {dialect.MySQL, schema.TypeUint64, []byte("18446744073709551615"), `18446744073709551615`, uint64(math.MaxUint64), false},
		"text in integer":      {dialect.SQLite, schema.TypeInt, "12", `{"text":"12"}`, "12", true},
		"float in integer":     {dialect.SQLite, schema.TypeInt, 1.5, `{"float":"1.5"}`, 1.5, true},
		"float":                {dialect.SQLite, schema.TypeFloat64, 0.30000000000000004, `0.30000000000000004`, 0.30000000000000004, false},
		"float32":              {dialect.Postgres, schema.TypeFloat32, float64(float32(0.1)), `0.1`, 0.1, false},
		"largest float":        {dialect.SQLite, schema.TypeFloat64, math.MaxFloat64, `1.7976931348623157e+308`, math.MaxFloat64, false},
		"infinity":             {dialect.Postgres, schema.TypeFloat64, math.Inf(-1), `{"float":"-Inf"}`, math.Inf(-1), true},
		"time":                 {dialect.SQLite, schema.TypeTime, at, `"2024-02-29T22:59:58.123456789Z"`, at.UTC(), false},
		"time that is a text":  {dialect.SQLite, schema.TypeTime, "soon", `{"text":"soon"}`, "soon", true},
		"uuid":                 {dialect.MySQL, schema.TypeUUID, []byte(id), `"` + id + `"`, id, false},
		"uuid that is a text":  {dialect.SQLite, schema.TypeUUID, "x", `{"text":"x"}`, "x", true},
		"bytes":                {dialect.SQLite, schema.TypeBytes, []byte{0, 255}, `"AP8="`, []byte{0, 255}, false},
		"empty bytes":          {dialect.MySQL, schema.TypeBytes, []byte{}, `""`, []byte{}, false},
		"text":                 {dialect.MySQL, schema.TypeText, []byte("<a>\n\"\u2028\U0001f600"), `"<a>\n\"\u2028` + "\U0001f600\"", "<a>\n\"\u2028\U0001f600", false},
		"bytes in text":        {dialect.SQLite, schema.TypeText, []byte("a"), `{"base64":"YQ=="}`, []byte("a"), true},
		"text without meaning": {dialect.SQLite, schema.TypeText, "a\xff", `{"base64":"Yf8="}`, []byte("a\xff"), true},
		"json":                 {dialect.SQLite, schema.TypeJSON, []byte(`{"a": 1}`), `"{\"a\": 1}"`, `{"a": 1}`, false},
		"json null":            {dialect.Postgres, schema.TypeJSON, "null", `"null"`, "null", false},
		"invalid json":         {dialect.SQLite, schema.TypeJSON, `{`, `{"text":"{"}`, `{`, true},
	} {
		t.Run(name, func(t *testing.T) {
			line, err := appendValue(nil, tt.dialect, tt.field, tt.stored)
			require.NoError(t, err)
			assert.Equal(t, tt.line, string(line))
			value, isSpecial, err := parseValue(tt.field, line)
			require.NoError(t, err)
			assert.Equal(t, tt.want, value)
			assert.Equal(t, tt.special, isSpecial)
		})
	}

	_, err := appendValue(nil, dialect.Postgres, schema.TypeTime, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))
	require.ErrorContains(t, err, "the year 10000")
	_, err = appendValue(nil, dialect.SQLite, schema.TypeText, struct{}{})
	require.Error(t, err)
}

// The row of an archive can have anything.
func TestParseWrongValues(t *testing.T) {
	for _, tt := range []struct {
		field   schema.FieldType
		content string
	}{
		{schema.TypeBool, `1`}, {schema.TypeBool, `"true"`}, {schema.TypeInt, `1.5`}, {schema.TypeInt, `"1"`}, {schema.TypeInt, `1e3`},
		{schema.TypeUint64, `18446744073709551616`}, {schema.TypeFloat64, `1e999`}, {schema.TypeFloat64, `"1"`},
		{schema.TypeTime, `"2024"`}, {schema.TypeTime, `1`}, {schema.TypeUUID, `"x"`}, {schema.TypeUUID, `"urn:uuid:00112233-4455-6677-8899-aabbccddeeff"`},
		{schema.TypeBytes, `"%"`}, {schema.TypeJSON, `"{"`}, {schema.TypeText, `[1]`}, {schema.TypeText, `{}`}, {schema.TypeText, `{"int":"x"}`},
		{schema.TypeText, `{"base64":"%"}`}, {schema.TypeText, `{"int":1}`},
	} {
		_, _, err := parseValue(tt.field, []byte(tt.content))
		assert.Error(t, err, "%s %s", tt.field, tt.content)
	}

	types := []schema.FieldType{schema.TypeInt, schema.TypeText}
	for line, message := range map[string]string{
		`[1]`: "1 values, but the table has 2 columns", `[1,"a",2]`: "3 values", `{"a":1}`: "cannot unmarshal", `["a","a"]`: "column 1",
	} {
		require.ErrorContains(t, parseRow([]byte(line), types, make([]any, 2), make([]bool, 2)), message)
	}
}

func TestCheckValue(t *testing.T) {
	const my, pg, lite = dialect.MySQL, dialect.Postgres, dialect.SQLite
	field := func(fieldType schema.FieldType) *schema.Field { return &schema.Field{Type: fieldType, Optional: true} }
	sized := func(fieldType schema.FieldType, size int64) *schema.Field {
		return &schema.Field{Type: fieldType, Size: size}
	}
	enum := &schema.Field{Type: schema.TypeEnum, Enums: []*schema.FieldEnum{{Value: "a"}}}
	text := func(n int) string { return string(make([]byte, n)) }
	letters := func(n int) (s string) {
		for range n {
			s += "\u00e4"
		}
		return s
	}
	for name, tt := range map[string]struct {
		dialect string
		field   *schema.Field
		value   any
		want    string
	}{
		"null":                    {pg, field(schema.TypeInt), nil, ""},
		"null of a required one":  {pg, &schema.Field{Type: schema.TypeInt}, nil, "required"},
		"int8":                    {my, field(schema.TypeInt8), int64(-128), ""},
		"int8 too small":          {my, field(schema.TypeInt8), int64(-129), "too large for the type int8"},
		"uint64":                  {my, field(schema.TypeUint64), uint64(math.MaxUint64), ""},
		"uint64 in postgres":      {pg, field(schema.TypeUint64), uint64(math.MaxUint64), "too large for the type uint64"},
		"negative unsigned":       {my, field(schema.TypeUint), int64(-1), "too large"},
		"zero time":               {my, field(schema.TypeTime), time.Time{}, "0001-01-01"},
		"zero time in postgres":   {pg, field(schema.TypeTime), time.Time{}, ""},
		"bytes":                   {my, field(schema.TypeBytes), make([]byte, 65535), ""},
		"too many bytes":          {my, field(schema.TypeBytes), make([]byte, 65536), "can only have 65535"},
		"bytes in medium":         {my, sized(schema.TypeBytes, 65536), make([]byte, 65536), ""},
		"text with 0":             {pg, field(schema.TypeText), "a\x00", "character 0"},
		"text with 0 in mysql":    {my, field(schema.TypeText), text(3), ""},
		"varchar":                 {my, field(schema.TypeString), letters(255), ""},
		"varchar too long":        {my, field(schema.TypeString), letters(256), "256 characters, but the column can only have 255"},
		"long varchar in sqlite":  {lite, field(schema.TypeString), letters(256), ""},
		"long varchar with size":  {my, sized(schema.TypeString, 300), letters(300), ""},
		"longtext":                {my, field(schema.TypeText), letters(300), ""},
		"enum":                    {my, enum, "a", ""},
		"unknown enum":            {my, enum, "b", `"b", which is not one of the values`},
		"unknown enum elsewhere":  {pg, enum, "b", ""},
		"json":                    {pg, field(schema.TypeJSON), `{"a":"\\u0000 \ud83d\ude00 \n"}`, ""},
		"json with 0":             {pg, field(schema.TypeJSON), `{"a":"\u0000"}`, "u0000"},
		"json with a high half":   {pg, field(schema.TypeJSON), `["\ud83d"]`, "half of a character"},
		"json with a low half":    {pg, field(schema.TypeJSON), `["\ude00"]`, "half of a character"},
		"json with 0 in mysql":    {my, field(schema.TypeJSON), `{"a":"\u0000"}`, ""},
		"json with half at end":   {pg, field(schema.TypeJSON), `["\ud83da"]`, "half of a character"},
		"json with escaped slash": {pg, field(schema.TypeJSON), `["\\\u0000"]`, "u0000"},
	} {
		t.Run(name, func(t *testing.T) {
			got := checkValue(tt.dialect, tt.field, tt.value)
			if tt.want == "" {
				assert.Empty(t, got)
			} else {
				assert.Contains(t, got, tt.want)
			}
		})
	}
	assert.Less(t, len(checkValue(my, enum, letters(5000))), 300)
}

package schema

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func lookupBuilder(tb testing.TB, count int) *Builder {
	tb.Helper()
	schemas := map[string]*Schema{}
	for i := range count {
		s := &Schema{Name: fmt.Sprintf("s%03d", i), Namespace: fmt.Sprintf("s%03d", i), LabelFieldName: "f0"}
		for j := range 10 {
			s.Fields = append(s.Fields, &Field{Name: fmt.Sprintf("f%d", j), Type: TypeString})
		}
		schemas[s.Name] = s
	}
	builder, err := NewBuilderFromSchemas("", schemas)
	require.NoError(tb, err)

	return builder
}

func TestSchemasOrder(t *testing.T) {
	for range 3 {
		for i, s := range lookupBuilder(t, 20).Schemas() {
			assert.Equal(t, fmt.Sprintf("s%03d", i), s.Name)
		}
	}
}

func TestSchemaStoredUnderAnotherKey(t *testing.T) {
	builder := lookupBuilder(t, 1)
	builder.ReplaceSchema("old", &Schema{Name: "new"})
	s, err := builder.Schema("new")
	require.NoError(t, err)
	assert.Equal(t, "new", s.Name)
	_, err = builder.Schema("old")
	assert.Error(t, err)
}

func BenchmarkBuilderSchema(b *testing.B) {
	builder := lookupBuilder(b, 50)
	b.ReportAllocs()
	for b.Loop() {
		_, _ = builder.Schema("s033")
	}
}

func BenchmarkSchemaHasField(b *testing.B) {
	s, _ := lookupBuilder(b, 1).Schema("s000")
	b.ReportAllocs()
	for b.Loop() {
		s.HasField("f9")
	}
}

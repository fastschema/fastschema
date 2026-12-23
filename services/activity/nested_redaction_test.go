package activityservice

import (
	"encoding/json"
	"testing"

	"github.com/fastschema/fastschema/entity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRedactNestedValues(t *testing.T) {
	r := newRedactor(nil)
	secret := func() *entity.Entity { return entity.New().Set("name", "alice").Set("password", "s3cret") }
	values := map[string]any{
		"entity":   secret(),
		"entities": []*entity.Entity{secret()},
		"map":      map[string]any{"list": []any{map[string]any{"api_key": "s3cret", "name": "alice"}}},
	}
	for name, value := range values {
		t.Run(name, func(t *testing.T) {
			snapshot, err := json.Marshal(r.snapshot(entity.New().Set("field", value)))
			require.NoError(t, err)
			assert.NotContains(t, string(snapshot), "s3cret")
			assert.Contains(t, string(snapshot), "alice")

			changes, _ := r.computeDelta(nil, entity.New().Set("$set", value))
			delta, err := json.Marshal(changes)
			require.NoError(t, err)
			assert.NotContains(t, string(delta), "s3cret")
			assert.Contains(t, string(delta), "alice")
		})
	}
	assert.Equal(t, "s3cret", secret().Get("password"), "the data itself must not change")
}

func TestRedactFieldsIgnoreCase(t *testing.T) {
	r := newRedactor([]string{" SSN ", "taxNumber"})
	assert.True(t, r.shouldRedact("ssn"))
	assert.True(t, r.shouldRedact("taxnumber_old"))
}

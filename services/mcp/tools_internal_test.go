package mcpservice

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHasKey(t *testing.T) {
	for data, expected := range map[string]bool{
		`{"password": 1}`: true,
		`{"a": [1, {"b": {}}, {"c": "x", "password": 1}]}`: true,
		`{"a": {"password": 1}, "a": {}}`:                  true,
		`{"a": [], "password": 1}`:                         true,
		`{"a": {}, "p\u0061ssword": 1}`:                    true,
		`{"a": "password", "b": ["password"]}`:             false,
		`{"a": [{}, "password", null, "password"]}`:        false,
		`{"Password": 1}`:                                  false,
		`["password"]`:                                     false,
		`{`:                                                false,
		``:                                                 false,
	} {
		assert.Equal(t, expected, hasKey(json.RawMessage(data), "password"), data)
	}
}

func TestRecordID(t *testing.T) {
	for data, expected := range map[string]string{
		`1`: "1", `-1`: "-1", `"a b"`: "a b", `18446744073709551615`: "18446744073709551615",
		`1.5`: "", `1e3`: "", `""`: "", `true`: "", `[1]`: "", `{}`: "", `-`: "",
	} {
		id, ok := recordID(json.RawMessage(data))
		assert.Equal(t, expected != "", ok, data)
		if ok {
			assert.Equal(t, expected, id)
		}
	}
}

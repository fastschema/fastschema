package schemaservice_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSchemaServiceInvalidRules(t *testing.T) {
	_, _, server := createSchemaService(t, &testSchemaSeviceConfig{
		extraSchemas: map[string]string{"category": categorySchemaJSON},
	})
	invalid := strings.Replace(categorySchemaJSON, `"unique": true,`, `"validation": {"min_length": 3, "max_length": 2, "pattern": "("},`, 1)
	check := func(method, target, contentType, body string) {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		resp := utils.Must(server.Test(req))
		response := utils.Must(utils.ReadCloserToString(resp.Body))
		assert.Equal(t, 422, resp.StatusCode, response)
		assert.Contains(t, response, `"code":"field.validation.range_invalid","field":"name"`)
		assert.Contains(t, response, `"code":"field.validation.pattern_invalid","field":"name"`)
	}

	check("PUT", "/schema/category", "application/json", `{"schema": `+invalid+`}`)
	other := strings.Replace(invalid, `"category"`, `"other"`, 1)
	check("POST", "/schema", "application/json", other)
	check("POST", "/schema/import", "multipart/form-data; boundary=x",
		"--x\r\nContent-Disposition: form-data; name=\"file\"; filename=\"other.json\"\r\n\r\n"+other+"\r\n--x--\r\n")
}

// A schema file does not have the system fields, so their rules would be lost.
func TestSchemaServiceRulesOfSystemField(t *testing.T) {
	_, _, server := createSchemaService(t, nil)
	send := func(method, body string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(method, "/schema/user", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp := utils.Must(server.Test(req))
		return resp.StatusCode, utils.Must(utils.ReadCloserToString(resp.Body))
	}

	_, body := send("GET", "")
	current := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(body), &current))
	update := func(change func(email map[string]any)) (int, string) {
		t.Helper()
		data := current["data"].(map[string]any)
		for _, field := range data["fields"].([]any) {
			if field := field.(map[string]any); field["name"] == "email" {
				change(field)
			}
		}
		return send("PUT", string(utils.Must(json.Marshal(map[string]any{"schema": data}))))
	}

	status, body := update(func(email map[string]any) { email["validation"] = map[string]any{"max_length": 50} })
	assert.Equal(t, 400, status, body)
	assert.Contains(t, body, "the validation rules of the system field 'email' cannot be changed")

	status, body = update(func(email map[string]any) { email["validation"] = map[string]any{} })
	assert.Equal(t, 200, status, body)
}

func TestSchemaServiceKeepsRulesFromUserFile(t *testing.T) {
	_, _, server := createSchemaService(t, &testSchemaSeviceConfig{extraSchemas: map[string]string{
		"user": `{"name": "user", "namespace": "users", "label_field": "username", "fields": [
			{"type": "string", "name": "email", "label": "Email", "optional": true, "validation": {"max_length": 50}}
		]}`,
	}})
	send := func(method, body string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(method, "/schema/user", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp := utils.Must(server.Test(req))
		return resp.StatusCode, utils.Must(utils.ReadCloserToString(resp.Body))
	}

	_, body := send("GET", "")
	require.Contains(t, body, `"validation":{"max_length":50}`)
	data := strings.TrimSuffix(strings.TrimPrefix(body, `{"data":`), "}")
	for _, rules := range []string{`{"max_length":50}`, `{"max_length":60}`} {
		status, body := send("PUT", `{"schema": `+strings.Replace(data, `{"max_length":50}`, rules, 1)+`}`)
		assert.Equal(t, 200, status, body)
		_, body = send("GET", "")
		assert.Contains(t, body, `"validation":`+rules)
	}
}

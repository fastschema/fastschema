package schemaservice_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const defaultField = `{"type": "bool", "name": "done", "label": "Done", "optional": true, "default": "yes"}`

func categoryWith(name string, fields ...string) string {
	return `{"name": "` + name + `", "namespace": "` + name + `s", "label_field": "name", "fields": [
		{"type": "string", "name": "name", "label": "Name"}, ` + strings.Join(fields, ", ") + `]}`
}

func TestSchemaServiceInvalidDefaults(t *testing.T) {
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{
		extraSchemas: map[string]string{"old": categoryWith("old", defaultField)},
	})
	send := func(status int, method, target, contentType, body string) string {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		resp := utils.Must(server.Test(req))
		response := utils.Must(utils.ReadCloserToString(resp.Body))
		require.Equal(t, status, resp.StatusCode, response)
		return response
	}
	update := func(status int, options, name string, fields ...string) string {
		t.Helper()
		return send(status, "PUT", "/schema/"+name, "application/json", `{`+options+`"schema": `+categoryWith(name, fields...)+`}`)
	}

	added := `{"type": "int", "name": "size", "label": "Size", "optional": true, "default": 1.5}`
	other := categoryWith("other", defaultField, added)
	response := send(400, "POST", "/schema", "application/json", other)
	assert.Contains(t, response, `"code":"field.default_invalid","field":"done"`)
	assert.Contains(t, response, `"code":"field.default_invalid","field":"size"`)
	warnings := func() []*logger.MockLoggerMessage {
		return utils.Filter(app.log.Messages, func(m *logger.MockLoggerMessage) bool {
			return strings.Contains(m.String(), "the default cannot be used")
		})
	}
	assert.Empty(t, warnings())

	// The export of an app can have such a default.
	send(200, "POST", "/schema/import", "multipart/form-data; boundary=x",
		"--x\r\nContent-Disposition: form-data; name=\"file\"; filename=\"other.json\"\r\n\r\n"+other+"\r\n--x--\r\n")
	require.Len(t, warnings(), 2)
	assert.Contains(t, warnings()[0].String(), "schema 'other', field 'done': the default cannot be used: Done must be true or false")
	assert.Contains(t, warnings()[1].String(), "schema 'other', field 'size'")

	// A default that the schema already has does not prevent other changes.
	response = update(400, "", "old", defaultField, added)
	assert.NotContains(t, response, `"field":"done"`)
	assert.Contains(t, response, `"field":"size"`)
	assert.Contains(t, update(400, "", "old", strings.Replace(defaultField, "yes", "no", 1)), `"field":"done"`)
	assert.Contains(t, update(400, "", "old", strings.Replace(defaultField, "bool", "float64", 1)), `"field":"done"`)
	note := `{"type": "string", "name": "note", "label": "Note", "optional": true}`
	update(200, "", "old", defaultField, note)
	renamed := strings.Replace(defaultField, `"done"`, `"finished"`, 1)
	assert.Contains(t, update(400, "", "old", renamed, note), `"field":"finished"`)
	update(200, `"rename_fields": [{"from": "done", "to": "finished"}], `, "old", renamed, note)
	update(200, "", "old", strings.Replace(renamed, `"yes"`, `true`, 1), note)
}

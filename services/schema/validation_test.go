package schemaservice_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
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

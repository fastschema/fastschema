package contentservice_test

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
)

func TestContentServiceIntegers(t *testing.T) {
	service, server := createContentService(t)
	model := utils.Must(service.DB().Model("blog"))
	id := utils.Must(model.CreateFromJSON(t.Context(), `{"name": "Blog", "views": 5}`))
	assert.Equal(t, schema.TypeInt, model.Schema().Field("views").Type)

	request := func(method, target, body string) (int, string) {
		resp := utils.Must(server.Test(httptest.NewRequest(method, target, strings.NewReader(body))))
		return resp.StatusCode, utils.Must(utils.ReadCloserToString(resp.Body))
	}

	filter := url.QueryEscape(fmt.Sprintf(`{"id": %v}`, id))
	for _, target := range []string{
		"POST /content/blog",
		fmt.Sprintf("PUT /content/blog/%v", id),
		"PUT /content/blog/update?filter=" + filter,
	} {
		method, path, _ := strings.Cut(target, " ")
		// The last two are whole numbers after the JSON is read.
		for _, value := range []string{`1.5`, `"1.5"`, `1e300`, `1.00000000000000000001`, `9007199254740993.5`} {
			bodies := []string{`{"name": "New", "views": ` + value + `}`}
			if method == "PUT" {
				bodies = append(bodies, `{"$set": {"views": `+value+`}}`)
				if value[0] != '"' {
					bodies = append(bodies, `{"$add": {"views": `+value+`}}`)
				}
			}
			for _, body := range bodies {
				status, response := request(method, path, body)
				assert.Equal(t, 400, status, "%s %s", target, body)
				assert.Contains(t, response, `"code":"VALIDATION_FAILED"`, "%s %s", target, body)
				assert.Contains(t, response, `"fields":[{"field":"views","rule":"type"`, "%s %s", target, body)
			}
		}
		status, response := request(method, path, `{"name": "New", "views": 2.0}`)
		assert.Equal(t, 200, status, response)
	}

	status, response := request("GET", "/content/blog", "")
	assert.Equal(t, 200, status, response)
}

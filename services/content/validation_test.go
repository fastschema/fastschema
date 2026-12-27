package contentservice_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContentServiceBrokenRules(t *testing.T) {
	service, server := createContentService(t)
	model := utils.Must(service.DB().Model("blog"))
	id := utils.Must(model.CreateFromJSON(t.Context(), `{"name": "An old name that is too long"}`))
	maxLength := 5
	model.Schema().Field("name").Validation = &schema.FieldValidation{MaxLength: &maxLength}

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
		status, response := request(method, path, `{"name": "secret name"}`)
		assert.Equal(t, 422, status, target)
		result := struct{ Error json.RawMessage }{}
		require.NoError(t, json.Unmarshal([]byte(response), &result))
		assert.JSONEq(t, `{
			"code": "VALIDATION_FAILED",
			"message": "Name must have at most 5 characters",
			"data": {"fields": [{
				"field": "name", "rule": "max_length",
				"message": "Name must have at most 5 characters", "params": {"max_length": 5}
			}]}
		}`, string(result.Error), target)
	}

	// Old values are only checked if a request has them.
	status, response := request("PUT", fmt.Sprintf("/content/blog/%v", id), `{"tags": null}`)
	assert.Equal(t, 200, status, response)
	status, response = request("GET", fmt.Sprintf("/content/blog/%v", id), "")
	assert.Equal(t, 200, status)
	data := struct{ Data map[string]any }{}
	require.NoError(t, json.Unmarshal([]byte(response), &data))
	assert.Equal(t, "An old name that is too long", data.Data["name"])
}

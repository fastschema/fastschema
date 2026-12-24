package contentservice_test

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
)

// An empty list looks like a request to remove all related records, but it changes
// nothing. It must not be answered with success.
func TestContentServiceUpdateEmptyRelation(t *testing.T) {
	service, server := createContentService(t)
	tag := utils.Must(utils.Must(service.DB().Model("tag")).Create(t.Context(), entity.New().Set("name", "tag")))
	blogs := utils.Must(service.DB().Model("blog"))
	blog := utils.Must(blogs.Create(t.Context(), entity.New().
		Set("name", "blog").Set("tags", entity.New().Set("id", tag))))
	put := func(url, body string) (int, string) {
		resp := utils.Must(server.Test(httptest.NewRequest("PUT", url, strings.NewReader(body))))
		return resp.StatusCode, utils.Must(utils.ReadCloserToString(resp.Body))
	}
	one, all := fmt.Sprintf("/content/blog/%v", blog), "/content/blog/update"

	for _, url := range []string{one, all} {
		for _, body := range []string{`{"name": "new", "tags": []}`, `{"tags": [ ]}`, `{"$set": {"tags": []}}`} {
			status, response := put(url, body)
			assert.Equal(t, 400, status, body)
			assert.Contains(t, response, "tags", body)
			assert.Contains(t, response, "$clear", body)
		}
	}
	record := utils.Must(blogs.Query().Select("name", "tags").First(t.Context()))
	assert.Equal(t, "blog", record.GetString("name"))
	assert.NotNil(t, record.Get("tags"))

	for _, body := range []string{`{"tags": null}`, `{"tags": {"$add": []}}`, `{"name": "[]"}`} {
		status, response := put(one, body)
		assert.Equal(t, 200, status, body+response)
	}
	assert.NotNil(t, utils.Must(blogs.Query().Select("tags").First(t.Context())).Get("tags"))

	status, response := put(one, `{"tags": {"$clear": true}}`)
	assert.Equal(t, 200, status, response)
	assert.Nil(t, utils.Must(blogs.Query().Select("tags").First(t.Context())).Get("tags"))
}

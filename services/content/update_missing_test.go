package contentservice_test

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
)

func TestContentServiceUpdateMissing(t *testing.T) {
	service, server := createContentService(t)
	model := utils.Must(service.DB().Model("blog"))
	id := utils.Must(model.Create(t.Context(), entity.New().Set("name", "same")))
	put := func(id any) (int, string) {
		req := httptest.NewRequest("PUT", fmt.Sprintf("/content/blog/%v", id), strings.NewReader(`{"name": "same"}`))
		resp := utils.Must(server.Test(req))
		return resp.StatusCode, utils.Must(utils.ReadCloserToString(resp.Body))
	}

	status, response := put(999)
	assert.Equal(t, 404, status, response)
	assert.Contains(t, response, "does not exist")

	// A record that does not change exists.
	status, response = put(id)
	assert.Equal(t, 200, status, response)

	utils.Must(model.Mutation().Where(db.EQ("id", id)).Delete(t.Context()))
	status, _ = put(id)
	assert.Equal(t, 404, status)
}

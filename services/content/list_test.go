package contentservice_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	contentservice "github.com/fastschema/fastschema/services/content"
	"github.com/stretchr/testify/assert"
)

type TestListItem struct {
	ID   any    `json:"id"`
	Name string `json:"name"`
}

type TestPagination struct {
	Total       uint            `json:"total"`
	PerPage     uint            `json:"per_page"`
	CurrentPage uint            `json:"current_page"`
	LastPage    uint            `json:"last_page"`
	Items       []*TestListItem `json:"items"`
}

type TestResponse struct {
	Data *TestPagination `json:"data"`
}

func TestNewPagination(t *testing.T) {
	total := uint(100)
	perPage := uint(10)
	currentPage := uint(1)
	data := []*entity.Entity{
		entity.New(1),
		entity.New(2),
		entity.New(3),
		entity.New(4),
		entity.New(5),
	}

	pagination := contentservice.NewPagination(total, perPage, currentPage, data)

	assert.NotNil(t, pagination)
	assert.Equal(t, total, pagination.Total)
	assert.Equal(t, perPage, pagination.PerPage)
	assert.Equal(t, currentPage, pagination.CurrentPage)
	assert.Equal(t, uint(math.Ceil(float64(total)/float64(perPage))), pagination.LastPage)
	assert.Equal(t, data, pagination.Items)
}

func TestContentServiceList(t *testing.T) {
	cs, server := createContentService(t)

	// Case 1: schema not found
	req := httptest.NewRequest("GET", "/content/test", nil)
	resp := utils.Must(server.Test(req))
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 400, resp.StatusCode)
	assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), `"message":"model test not found"`)

	// create 10 blog posts
	blogModel := utils.Must(cs.DB().Model("blog"))
	for i := 0; i < 10; i++ {
		utils.Must(blogModel.CreateFromJSON(context.Background(), fmt.Sprintf(`{"name": "test blog %d"}`, i+1)))
	}

	// create 10 blog users
	userModel := utils.Must(cs.DB().Model("user"))
	for i := 0; i < 10; i++ {
		utils.Must(userModel.CreateFromJSON(context.Background(), fmt.Sprintf(`{"username": "user%d", "password": "123", "provider": "local"}`, i+1)))
	}

	// Case 2: invalid predicate
	req = httptest.NewRequest("GET", "/content/blog?filter=invalid", nil)
	resp = utils.Must(server.Test(req))
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 400, resp.StatusCode)

	// Case 3: list success with limit, sort, select
	req = httptest.NewRequest("GET", "/content/blog?limit=3&sort=-id&select=name", nil)
	resp = utils.Must(server.Test(req))
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 200, resp.StatusCode)
	response := utils.Must(utils.ReadCloserToString(resp.Body))

	var data TestResponse
	assert.NoError(t, json.Unmarshal([]byte(response), &data))
	paginatedData := data.Data
	assert.Equal(t, uint(10), paginatedData.Total)
	assert.Equal(t, uint(3), paginatedData.PerPage)
	assert.Equal(t, uint(1), paginatedData.CurrentPage)
	assert.Equal(t, uint(4), paginatedData.LastPage)
	assert.Len(t, paginatedData.Items, 3)
	assert.Equal(t, "test blog 10", paginatedData.Items[0].Name)
	assert.Equal(t, float64(10), paginatedData.Items[0].ID)

	// Case 4: list success with filter id less than 5
	req = httptest.NewRequest("GET", `/content/blog?filter={"id":{"$lt":5}}&sort=id`, nil)
	resp = utils.Must(server.Test(req))
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 200, resp.StatusCode)
	response = utils.Must(utils.ReadCloserToString(resp.Body))

	assert.NoError(t, json.Unmarshal([]byte(response), &data))
	paginatedData = data.Data
	assert.Equal(t, uint(4), paginatedData.Total)
	assert.Equal(t, uint(10), paginatedData.PerPage)
	assert.Equal(t, uint(1), paginatedData.CurrentPage)
	assert.Equal(t, uint(1), paginatedData.LastPage)
	assert.Len(t, paginatedData.Items, 4)
	assert.Equal(t, "test blog 1", paginatedData.Items[0].Name)
	assert.Equal(t, float64(1), paginatedData.Items[0].ID)

	// Case 5: list user with default select fields
	req = httptest.NewRequest("GET", "/content/user", nil)
	resp = utils.Must(server.Test(req))
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 200, resp.StatusCode)
	response = utils.Must(utils.ReadCloserToString(resp.Body))

	assert.NoError(t, json.Unmarshal([]byte(response), &data))
	paginatedData = data.Data
	assert.Equal(t, uint(10), paginatedData.Total)
	assert.Equal(t, uint(10), paginatedData.PerPage)
	assert.Equal(t, uint(1), paginatedData.CurrentPage)
	assert.Equal(t, uint(1), paginatedData.LastPage)
	assert.Contains(t, response, `"id":`)
	assert.Contains(t, response, `"username":`)
	assert.Contains(t, response, `"roles":`)
	assert.Contains(t, response, `"created_at":`)
}

// Fields hidden by a getter must stay hidden whichever query loads the relation.
func TestContentServiceRelationHidesUserPassword(t *testing.T) {
	cs, server := createContentService(t)
	ctx := context.Background()
	userModel := utils.Must(cs.DB().Model("user"))
	roleModel := utils.Must(cs.DB().Model("role"))
	fileModel := utils.Must(cs.DB().Model("file"))

	ownerID := utils.Must(userModel.CreateFromJSON(ctx, `{"username": "owner", "password": "secret", "provider": "local"}`))
	fileID := utils.Must(fileModel.CreateFromJSON(ctx, fmt.Sprintf(`{
		"disk": "public", "name": "avatar", "path": "avatar.png", "type": "image/png", "size": 1, "owner": {"id": "%v"}
	}`, ownerID)))
	users := make([]string, 0, 2)
	for i := range 2 {
		userID := utils.Must(userModel.CreateFromJSON(ctx, fmt.Sprintf(`{
			"username": "user%d", "password": "secret", "provider": "local", "avatar": {"id": "%v"}
		}`, i, fileID)))
		users = append(users, fmt.Sprintf(`{"id": "%v"}`, userID))
	}
	roleID := utils.Must(roleModel.CreateFromJSON(ctx, fmt.Sprintf(
		`{"name": "editor", "users": [%s]}`, strings.Join(users, ","),
	)))

	options := map[string]string{
		"no options":       ``,
		"limit":            `{"users":{"limit":1}}`,
		"offset":           `{"users":{"offset":1}}`,
		"limit and select": `{"users":{"limit":1,"select":["username","password"]}}`,
	}

	// role.users is m2m, file.users is o2m.
	for schemaName, id := range map[string]any{"role": roleID, "file": fileID} {
		for optionName, option := range options {
			if schemaName == "file" && optionName == "limit and select" {
				continue // o2m needs the foreign key in the selected fields
			}
			for _, selected := range []string{"users", "users.username,users.password"} {
				for _, path := range []string{schemaName, fmt.Sprintf("%s/%v", schemaName, id)} {
					t.Run(fmt.Sprintf("%s/%s/%s", path, optionName, selected), func(t *testing.T) {
						req := httptest.NewRequest("GET", fmt.Sprintf(
							"/content/%s?select=%s&select_options=%s", path, selected, url.QueryEscape(option),
						), nil)
						resp := utils.Must(server.Test(req))
						defer func() { assert.NoError(t, resp.Body.Close()) }()
						body := utils.Must(utils.ReadCloserToString(resp.Body))
						assert.Equal(t, 200, resp.StatusCode, body)
						assert.Contains(t, body, `"username":"user`)
						assert.NotContains(t, body, `"password"`)
					})
				}
			}
		}
	}
}

// The sort option of a relation must only accept sortable columns, whichever
// query loads the relation.
func TestContentServiceRelationSort(t *testing.T) {
	cs, server := createContentService(t)
	ctx := context.Background()
	userModel := utils.Must(cs.DB().Model("user"))
	roleModel := utils.Must(cs.DB().Model("role"))
	fileModel := utils.Must(cs.DB().Model("file"))

	ownerID := utils.Must(userModel.CreateFromJSON(ctx, `{"username": "owner", "password": "secret", "provider": "local"}`))
	fileID := utils.Must(fileModel.CreateFromJSON(ctx, fmt.Sprintf(`{
		"disk": "public", "name": "avatar", "path": "avatar.png", "type": "image/png", "size": 1, "owner": {"id": "%v"}
	}`, ownerID)))
	users := make([]string, 0, 3)
	for _, name := range []string{"b", "a", "c"} {
		userID := utils.Must(userModel.CreateFromJSON(ctx, fmt.Sprintf(`{
			"username": "%s", "password": "secret", "provider": "local", "avatar": {"id": "%v"}
		}`, name, fileID)))
		users = append(users, fmt.Sprintf(`{"id": "%v"}`, userID))
	}
	roleID := utils.Must(roleModel.CreateFromJSON(ctx, fmt.Sprintf(
		`{"name": "editor", "users": [%s]}`, strings.Join(users, ","),
	)))

	sorts := map[string][]string{
		"username":  {"a", "b", "c"},
		"-username": {"c", "b", "a"},
		// Not columns of the table.
		"unknown":           nil,
		"-roles":            nil,
		"username DESC, id": nil,
		"(CASE WHEN 1=1 THEN username ELSE id END)":    nil,
		"-(SELECT password FROM users LIMIT 1)":        nil,
		"username`,(SELECT 1)":                         nil,
		`username",(SELECT 1)`:                         nil,
		"username) AS row_num FROM users; SELECT 1 --": nil,
	}
	windows := map[string]string{"no window": "", "limit": `,"limit":2`, "offset": `,"offset":1`}

	// role.users is m2m, file.users is o2m.
	for schemaName, id := range map[string]any{"role": roleID, "file": fileID} {
		for windowName, window := range windows {
			for sort, expected := range sorts {
				t.Run(fmt.Sprintf("%s/%s/%s", schemaName, windowName, sort), func(t *testing.T) {
					option := fmt.Sprintf(`{"users":{"sort":%s%s}}`, utils.Must(json.Marshal(sort)), window)
					req := httptest.NewRequest("GET", fmt.Sprintf(
						"/content/%s/%v?select=users&select_options=%s", schemaName, id, url.QueryEscape(option),
					), nil)
					resp := utils.Must(server.Test(req))
					defer func() { assert.NoError(t, resp.Body.Close()) }()
					body := utils.Must(utils.ReadCloserToString(resp.Body))
					if expected == nil {
						assert.NotEqual(t, 200, resp.StatusCode, body)
						// Rejected before a query was built, not by the database.
						assert.Regexp(t, "is not sortable|not found", body)
						return
					}

					assert.Equal(t, 200, resp.StatusCode, body)
					names := expected
					if windowName == "limit" {
						names = expected[:2]
					} else if windowName == "offset" {
						names = expected[1:]
					}
					found := []string{}
					for _, match := range regexp.MustCompile(`"username":"(\w+)"`).FindAllStringSubmatch(body, -1) {
						found = append(found, match[1])
					}
					assert.Equal(t, names, found)
				})
			}
		}
	}
}

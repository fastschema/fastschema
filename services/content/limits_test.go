package contentservice_test

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	cs "github.com/fastschema/fastschema/services/content"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContentServiceListPages(t *testing.T) {
	service, server := createContentService(t)
	model := utils.Must(service.DB().Model("blog"))
	for range 12 {
		utils.Must(model.Create(t.Context(), entity.New().Set("name", "blog")))
	}

	for _, tt := range []struct {
		query                          string
		status                         int
		items                          int
		perPage, currentPage, lastPage uint
	}{
		{"", 200, 10, 10, 1, 2},
		{"page=2", 200, 2, 10, 2, 2},
		{"page=0", 200, 10, 10, 1, 2},
		{"page=-1&limit=5", 200, 5, 5, 1, 3},
		{"limit=0", 200, 12, 0, 1, 1},
		{"page=3", 200, 0, 10, 3, 2},
		{"limit=-1", 400, 0, 0, 0, 0},
		{fmt.Sprintf("page=%d&limit=1000", math.MaxInt), 400, 0, 0, 0, 0},
	} {
		resp := utils.Must(server.Test(httptest.NewRequest("GET", "/content/blog?"+tt.query, nil)))
		var result struct {
			Data struct {
				cs.Pagination
				Items []any `json:"items"`
			} `json:"data"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&result), tt.query)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, tt.status, resp.StatusCode, tt.query)
		assert.Len(t, result.Data.Items, tt.items, tt.query)
		assert.Equal(t, tt.perPage, result.Data.PerPage, tt.query)
		assert.Equal(t, tt.currentPage, result.Data.CurrentPage, tt.query)
		assert.Equal(t, tt.lastPage, result.Data.LastPage, tt.query)
	}
}

// Without counting, a page has the same records and no total.
func TestContentServiceListWithoutCount(t *testing.T) {
	service, server := createContentService(t)
	model := utils.Must(service.DB().Model("blog"))
	for i := range 12 {
		utils.Must(model.Create(t.Context(), entity.New().Set("name", fmt.Sprintf("blog %d", i))))
	}

	list := func(query string) (int, map[string]any) {
		resp := utils.Must(server.Test(httptest.NewRequest("GET", "/content/blog?"+query, nil)))
		defer func() { require.NoError(t, resp.Body.Close()) }()
		var result struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&result), query)
		return resp.StatusCode, result.Data
	}

	for _, query := range []string{
		"limit=5", "limit=5&page=3", "limit=5&page=4", "limit=0", "sort=name",
		"filter=" + url.QueryEscape(`{"name":{"$like":"blog 1%"}}`),
	} {
		_, counted := list(query)
		status, same := list(query + "&count=true")
		assert.Equal(t, 200, status, query)
		assert.Equal(t, counted, same, query)
		assert.NotZero(t, counted["total"], query)

		status, uncounted := list(query + "&count=false")
		assert.Equal(t, 200, status, query)
		counted["total"], counted["last_page"] = float64(0), float64(0)
		assert.Equal(t, counted, uncounted, query)
	}

	status, _ := list("count=no")
	assert.Equal(t, 400, status)
}

// Requests that are not valid are errors of the client.
func TestContentServiceInvalidBody(t *testing.T) {
	service, server := createContentService(t)
	model := utils.Must(service.DB().Model("blog"))
	utils.Must(model.Create(t.Context(), entity.New().Set("name", "blog")))

	for name, body := range map[string]string{
		"empty":              "",
		"malformed object":   `{"name": {"a": }}`,
		"malformed array":    `{"name": [{"a": }]}`,
		"malformed value":    `{"name": [1, 2x]}`,
		"malformed string":   `{"name": "\x"}`,
		"too many levels":    strings.Repeat(`{"a":`, 5000) + "1" + strings.Repeat("}", 5000),
		"levels in an array": `{"name":` + strings.Repeat(`[`, 5000) + strings.Repeat("]", 5000) + "}",
	} {
		for _, target := range [][2]string{{"POST", "/content/blog"}, {"PUT", "/content/blog/1"}} {
			resp := utils.Must(server.Test(httptest.NewRequest(target[0], target[1], strings.NewReader(body))))
			assert.Equal(t, 400, resp.StatusCode, "%s %s: %s", target[0], name, utils.Must(utils.ReadCloserToString(resp.Body)))
		}
	}

	filter := url.QueryEscape(`{"name": {"$like": }}`)
	resp := utils.Must(server.Test(httptest.NewRequest("GET", "/content/blog?filter="+filter, nil)))
	assert.Equal(t, 400, resp.StatusCode, utils.Must(utils.ReadCloserToString(resp.Body)))
}

func TestContentServiceRelationDepth(t *testing.T) {
	service, server := createContentService(t)
	blogID := utils.Must(utils.Must(service.DB().Model("blog")).Create(t.Context(), entity.New().Set("name", "blog")))
	utils.Must(utils.Must(service.DB().Model("tag")).CreateFromJSON(t.Context(), `{"name": "tag"}`))
	assert.NotNil(t, blogID)
	allowed := strings.Repeat("tags.blogs.", 4) + "tags.name"
	tooDeep := strings.Repeat("tags.blogs.", 5) + "name"

	for _, target := range []string{"/content/blog", "/content/blog/1"} {
		for query, status := range map[string]int{
			"select=" + allowed: 200,
			"select=" + tooDeep: 400,
			"select=tags&select_options=" + url.QueryEscape(`{"tags":{"select":["blogs.`+strings.TrimPrefix(tooDeep, "tags.blogs.")+`"]}}`): 400,
			"select=tags&select_options=" + url.QueryEscape(`{"`+strings.TrimSuffix(tooDeep, ".name")+`.tags":{"limit":1}}`):                400,
		} {
			resp := utils.Must(server.Test(httptest.NewRequest("GET", target+"?"+query, nil)))
			assert.Equal(t, status, resp.StatusCode, "%s: %s", query, utils.Must(utils.ReadCloserToString(resp.Body)))
		}
	}
}

// An update that violates a constraint is an error of the client like a create.
func TestContentServiceUpdateConstraint(t *testing.T) {
	service, server := createContentService(t)
	model := utils.Must(service.DB().Model("user"))
	var id any
	for _, name := range []string{"first", "second"} {
		id = utils.Must(model.CreateFromJSON(t.Context(), `{"username": "`+name+`", "password": "test", "provider": "local"}`))
	}

	resp := utils.Must(server.Test(httptest.NewRequest(
		"PUT", fmt.Sprintf("/content/user/%v", id), strings.NewReader(`{"username": "first"}`),
	)))
	assert.Equal(t, 400, resp.StatusCode, utils.Must(utils.ReadCloserToString(resp.Body)))
}

package contentservice_test

import (
	"context"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
)

func TestContentServiceListSort(t *testing.T) {
	cs, server := createContentService(t)
	model := utils.Must(cs.DB().Model("tag"))
	now := time.Now()
	for name, age := range map[string]time.Duration{"b": 3, "a": 1, "c": 2} {
		_, err := model.Create(context.Background(), entity.New().
			Set("name", name).
			Set("created_at", now.Add(-age*time.Hour)).
			Set("updated_at", now.Add(age*time.Hour)))
		assert.NoError(t, err)
	}

	for sort, expected := range map[string]string{
		"created_at": "bca", "-created_at": "acb", "updated_at": "acb", "-updated_at": "bca",
		"-deleted_at": `column \"deleted_at\" is not sortable`,
		"blogs":       `column \"blogs\" is not sortable`,
		"-unknown":    `column tag.unknown not found`,
	} {
		t.Run(sort, func(t *testing.T) {
			resp := utils.Must(server.Test(httptest.NewRequest("GET", "/content/tag?sort="+sort, nil)))
			defer func() { assert.NoError(t, resp.Body.Close()) }()
			body := utils.Must(utils.ReadCloserToString(resp.Body))
			if len(expected) > 3 {
				assert.Equal(t, 400, resp.StatusCode, body)
				assert.Contains(t, body, expected)
				return
			}

			assert.Equal(t, 200, resp.StatusCode, body)
			names := ""
			for _, match := range regexp.MustCompile(`"name":"(\w)"`).FindAllStringSubmatch(body, -1) {
				names += match[1]
			}
			assert.Equal(t, expected, names)
		})
	}
}

// Records can have the same time, because databases store it in seconds.
func TestContentServiceListSortTies(t *testing.T) {
	cs, server := createContentService(t)
	model := utils.Must(cs.DB().Model("tag"))
	now := time.Now().Truncate(time.Second)
	for _, name := range []string{"a", "b", "c", "d"} {
		utils.Must(model.Create(context.Background(), entity.New().Set("name", name).Set("created_at", now)))
	}

	for sort, expected := range map[string]string{"created_at": "abcd", "-created_at": "dcba", "id": "abcd", "-id": "dcba"} {
		names := ""
		for _, page := range []string{"1", "2"} {
			resp := utils.Must(server.Test(httptest.NewRequest("GET", "/content/tag?limit=2&page="+page+"&sort="+sort, nil)))
			body := utils.Must(utils.ReadCloserToString(resp.Body))
			assert.NoError(t, resp.Body.Close())
			for _, match := range regexp.MustCompile(`"name":"(\w)"`).FindAllStringSubmatch(body, -1) {
				names += match[1]
			}
		}
		assert.Equal(t, expected, names, sort)
	}
}

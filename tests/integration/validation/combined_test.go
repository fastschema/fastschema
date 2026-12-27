package validation

import (
	"fmt"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	u "github.com/fastschema/fastschema/pkg/utils"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
)

// The databases do not agree on an update that changes a field more than once, but
// none of them may store a value that breaks a rule.
func testCombinedOperations(t *testing.T, client db.Client) {
	model := u.Must(client.Model("item"))
	values := []any{"absent", nil, 50}
	for _, plain := range values {
		for _, set := range values {
			for _, clear := range []bool{false, true} {
				for _, amount := range []int{0, 10, -60, 60} {
					data := entity.New()
					if plain != "absent" {
						data.Set("points", plain)
					}
					if set != "absent" {
						data.Set("$set", entity.New().Set("points", set))
					}
					if clear {
						data.Set("$clear", entity.New().Set("points", true))
					}
					if amount != 0 {
						data.Set("$add", entity.New().Set("points", amount))
					}

					id := u.Must(model.CreateFromJSON(h.Ctx(), `{"title": "Shirt", "points": 70}`))
					_, err := model.Mutation().Where(db.EQ("id", id)).Update(h.Ctx(), data)
					stored := u.Must(model.Query(db.EQ("id", id)).First(h.Ctx())).Get("points")
					if points, ok := stored.(int64); ok {
						assert.True(t, points >= 0 && points <= 100,
							fmt.Sprintf("plain=%v $set=%v $clear=%v $add=%v: stored %v, err=%v", plain, set, clear, amount, stored, err))
					}
				}
			}
		}
	}
}

func testLargeNumbers(t *testing.T, client db.Client) {
	model := u.Must(client.Model("item"))
	for _, value := range []any{int64(9007199254740993), "9007199254740993", "9007199254740993.0", "9007199254740993e0"} {
		_, err := model.Create(h.Ctx(), entity.New().Set("title", "Shirt").Set("big", value))
		assert.ErrorContains(t, err, "Big must be at most 9007199254740992", "%T %v", value, value)
	}
}

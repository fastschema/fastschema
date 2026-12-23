package db

import (
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
)

func DBNestedTx(t *testing.T, client db.Client) {
	createUser := func(tx db.Client, username string) error {
		_, err := utils.Must(tx.Model("user")).Create(h.Ctx(), entity.New().
			Set("name", username).
			Set("username", username).
			Set("provider", "local"))
		return err
	}
	usernames := func() []string {
		users := utils.Must(utils.Must(client.Model("user")).Query().Order("username").Get(h.Ctx()))
		return utils.Map(users, func(e *entity.Entity) string { return e.GetString("username") })
	}

	t.Run("inner_success_is_rolled_back_with_outer", func(t *testing.T) {
		h.ClearDBData(client, "users")
		err := db.WithTx(client, h.Ctx(), func(tx db.Client) error {
			assert.NoError(t, createUser(tx, "a_outer"))
			assert.NoError(t, db.WithTx(tx, h.Ctx(), func(tx db.Client) error {
				return createUser(tx, "b_inner")
			}))
			return assert.AnError
		})
		assert.Equal(t, assert.AnError, err)
		assert.Empty(t, usernames())
	})

	// A failed statement aborts a whole PostgreSQL transaction, so the outer
	// transaction can only go on if the inner one has its own savepoint.
	t.Run("outer_continues_after_inner_statement_error", func(t *testing.T) {
		h.ClearDBData(client, "users")
		assert.NoError(t, db.WithTx(client, h.Ctx(), func(tx db.Client) error {
			assert.NoError(t, createUser(tx, "a_outer"))
			assert.Error(t, db.WithTx(tx, h.Ctx(), func(tx db.Client) error {
				assert.NoError(t, createUser(tx, "b_inner"))
				return createUser(tx, "a_outer")
			}))
			return createUser(tx, "c_outer")
		}))
		assert.Equal(t, []string{"a_outer", "c_outer"}, usernames())
	})
}

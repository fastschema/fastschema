package db_test

import (
	"context"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
)

func TestWithTxSuccess(t *testing.T) {
	client, ctx := prepareTest()
	err := db.WithTx(client, ctx, func(tx db.Client) error {
		_, err := db.Create[TestCategory](ctx, tx, fs.Map{
			"name": "category 1",
		})
		assert.NoError(t, err)

		_, err = db.Create[TestCategory](ctx, tx, fs.Map{
			"name": "category 2",
		})
		assert.NoError(t, err)

		return nil
	})
	assert.NoError(t, err)
}

func TestWithTxCreateTxError(t *testing.T) {
	client, ctx := prepareTest()
	client.Close()
	err := db.WithTx(client, ctx, func(tx db.Client) error {
		return nil
	})
	assert.Error(t, err)
}

func TestWithTxCommitTwice(t *testing.T) {
	client, ctx := prepareTest()
	err := db.WithTx(client, ctx, func(tx db.Client) error {
		_, err := db.Create[TestCategory](ctx, tx, fs.Map{
			"name": "category 1",
		})
		assert.NoError(t, err)

		_, err = db.Create[TestCategory](ctx, tx, fs.Map{
			"name": "category 2",
		})
		assert.NoError(t, err)

		return tx.Commit()
	})
	assert.Error(t, err)
}

func TestWithTxReturnError(t *testing.T) {
	client, ctx := prepareTest()
	err := db.WithTx(client, ctx, func(tx db.Client) error {
		_, err := db.Create[TestCategory](ctx, tx, fs.Map{
			"name": "category 1",
		})
		assert.NoError(t, err)

		_, err = db.Create[TestCategory](ctx, tx, fs.Map{
			"name": "category 2",
		})
		assert.NoError(t, err)

		return assert.AnError
	})
	assert.Error(t, err)
}

func TestWithTxReturnErrorRollbackTwice(t *testing.T) {
	client, ctx := prepareTest()
	err := db.WithTx(client, ctx, func(tx db.Client) error {
		_, err := db.Create[TestCategory](ctx, tx, fs.Map{
			"name": "category 1",
		})
		assert.NoError(t, err)

		_, err = db.Create[TestCategory](ctx, tx, fs.Map{
			"name": "category 2",
		})
		assert.NoError(t, err)

		assert.NoError(t, tx.Rollback())

		return assert.AnError
	})
	assert.Error(t, err)
}

func categoryNames(t *testing.T, client db.Client, ctx context.Context) []string {
	t.Helper()
	categories, err := db.Builder[TestCategory](client).Order("id").Get(ctx)
	assert.NoError(t, err)
	names := make([]string, 0, len(categories))
	for _, category := range categories {
		names = append(names, category.Name)
	}
	return names
}

func createCategory(t *testing.T, tx db.Client, ctx context.Context, name string) {
	t.Helper()
	_, err := db.Create[TestCategory](ctx, tx, fs.Map{"name": name})
	assert.NoError(t, err)
}

func TestWithTxPanicRollsBackAndPropagates(t *testing.T) {
	client, ctx := prepareTest()
	assert.PanicsWithValue(t, "boom", func() {
		_ = db.WithTx(client, ctx, func(tx db.Client) error {
			createCategory(t, tx, ctx, "partial")
			panic("boom")
		})
	})
	assert.Empty(t, categoryNames(t, client, ctx))
}

func TestWithTxNestedSuccess(t *testing.T) {
	client, ctx := prepareTest()
	assert.NoError(t, db.WithTx(client, ctx, func(tx db.Client) error {
		createCategory(t, tx, ctx, "outer before")
		assert.NoError(t, db.WithTx(tx, ctx, func(tx db.Client) error {
			createCategory(t, tx, ctx, "inner")
			return nil
		}))
		createCategory(t, tx, ctx, "outer after")
		return nil
	}))
	assert.Equal(t, []string{"outer before", "inner", "outer after"}, categoryNames(t, client, ctx))
}

func TestWithTxNestedDoesNotCommitOuter(t *testing.T) {
	client, ctx := prepareTest()
	err := db.WithTx(client, ctx, func(tx db.Client) error {
		createCategory(t, tx, ctx, "outer")
		assert.NoError(t, db.WithTx(tx, ctx, func(tx db.Client) error {
			createCategory(t, tx, ctx, "inner")
			return nil
		}))
		return assert.AnError
	})
	assert.Equal(t, assert.AnError, err)
	assert.Empty(t, categoryNames(t, client, ctx))
}

func TestWithTxNestedErrorUndoesOnlyInner(t *testing.T) {
	client, ctx := prepareTest()
	assert.NoError(t, db.WithTx(client, ctx, func(tx db.Client) error {
		createCategory(t, tx, ctx, "outer before")
		err := db.WithTx(tx, ctx, func(tx db.Client) error {
			createCategory(t, tx, ctx, "middle")
			assert.NoError(t, db.WithTx(tx, ctx, func(tx db.Client) error {
				createCategory(t, tx, ctx, "innermost")
				return nil
			}))
			return assert.AnError
		})
		assert.Equal(t, assert.AnError, err)
		createCategory(t, tx, ctx, "outer after")
		return nil
	}))
	assert.Equal(t, []string{"outer before", "outer after"}, categoryNames(t, client, ctx))
}

func TestWithTxNestedErrorWithCanceledContext(t *testing.T) {
	client, ctx := prepareTest()
	assert.NoError(t, db.WithTx(client, ctx, func(tx db.Client) error {
		createCategory(t, tx, ctx, "outer")
		innerCtx, cancel := context.WithCancel(ctx)
		err := db.WithTx(tx, innerCtx, func(tx db.Client) error {
			createCategory(t, tx, innerCtx, "inner")
			cancel()
			return innerCtx.Err()
		})
		assert.ErrorIs(t, err, context.Canceled)
		return nil
	}))
	assert.Equal(t, []string{"outer"}, categoryNames(t, client, ctx))
}

func TestWithTxNestedPanicRecoveredByOuter(t *testing.T) {
	client, ctx := prepareTest()
	assert.NoError(t, db.WithTx(client, ctx, func(tx db.Client) error {
		createCategory(t, tx, ctx, "outer")
		assert.PanicsWithValue(t, "boom", func() {
			_ = db.WithTx(tx, ctx, func(tx db.Client) error {
				createCategory(t, tx, ctx, "inner")
				panic("boom")
			})
		})
		return nil
	}))
	assert.Equal(t, []string{"outer"}, categoryNames(t, client, ctx))
}

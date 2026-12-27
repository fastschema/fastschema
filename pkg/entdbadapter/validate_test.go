package entdbadapter

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const productSchema = `{"name": "product", "namespace": "products", "label_field": "title", "fields": [
	{"type": "uint64", "name": "id", "label": "ID", "db": {"key": "PRI", "increment": true}},
	{"type": "string", "name": "title", "label": "Title", "validation": {"min_length": 3, "max_length": 5}},
	{"type": "string", "name": "slug", "label": "Slug", "optional": true,
		"validation": {"pattern": "^[a-z-]+$", "message": "Use small letters and hyphens"}},
	{"type": "text", "name": "body", "label": "Body", "optional": true, "validation": {"not_empty": true}},
	{"type": "int64", "name": "stock", "label": "Stock", "optional": true, "validation": {"min": 0, "max": 100}},
	{"type": "float64", "name": "price", "label": "Price", "optional": true, "validation": {"min": 0.5}},
	{"type": "string", "name": "secret", "label": "Secret", "optional": true,
		"setter": "$args.Exist ? $args.Value + '-changed-by-the-setter' : $undefined", "validation": {"max_length": 6}},
	{"type": "string", "name": "note", "label": "Note", "optional": true, "size": 5}
]}`

func newProductClient(t *testing.T, hooks *db.Hooks) db.Client {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "product.json"), []byte(productSchema), 0o600))
	if hooks == nil {
		hooks = &db.Hooks{}
	}
	client, err := NewTestClient(t.TempDir(), utils.Must(schema.NewBuilderFromDir(dir)), func() *db.Hooks { return hooks })
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func fromJSON(t *testing.T, json string) *entity.Entity {
	t.Helper()
	return utils.Must(entity.NewEntityFromJSON(json))
}

// brokenRules returns the fields and rules of a validation error.
func brokenRules(t *testing.T, err error) []string {
	t.Helper()
	if err == nil {
		return nil
	}

	var statusError *errors.Error
	require.ErrorAs(t, err, &statusError, "%v", err)
	require.Equal(t, schema.CodeValidationFailed, statusError.Code)
	require.Equal(t, 422, statusError.Status)
	invalid, ok := statusError.Data.(*schema.ValidationError)
	require.True(t, ok)

	return utils.Map(invalid.Fields, func(f *schema.InvalidField) string { return f.Field + ":" + f.Rule })
}

func TestCreateChecksRules(t *testing.T) {
	client := newProductClient(t, nil)
	model := utils.Must(client.Model("product"))
	for name, test := range map[string]struct {
		data string
		want []string
	}{
		"valid":               {`{"title": "Shirt", "slug": "a-b", "body": "x", "stock": 100, "price": 0.5}`, nil},
		"characters":          {`{"title": "áéíóú"}`, nil},
		"null":                {`{"title": "Shirt", "slug": null, "body": null, "stock": null, "price": null}`, nil},
		"no rules":            {`{"title": "Shirt", "note": ""}`, nil},
		"all at once":         {`{"title": "ab", "slug": "A", "body": " \n", "stock": 101, "price": 0.4}`, []string{"title:min_length", "slug:pattern", "body:not_empty", "stock:max", "price:min"}},
		"empty":               {`{"title": "", "body": ""}`, []string{"title:min_length", "body:not_empty"}},
		"before the setter":   {`{"title": "Shirt", "secret": "123456"}`, nil},
		"too long for setter": {`{"title": "Shirt", "secret": "1234567"}`, []string{"secret:max_length"}},
		"number as text":      {`{"title": "Shirt", "stock": "101"}`, []string{"stock:max"}},
		"text as number":      {`{"title": "Shirt", "stock": "many"}`, []string{"stock:type"}},
		"number for a text":   {`{"title": 1234567}`, []string{"title:type"}},
		"object for a text":   {`{"title": {"a": 1}}`, []string{"title:type"}},
		"list for a text":     {`{"title": ["Shirt"]}`, []string{"title:type"}},
	} {
		t.Run(name, func(t *testing.T) {
			before := utils.Must(model.Query().Count(context.Background(), nil))
			_, err := model.Create(context.Background(), fromJSON(t, test.data))
			assert.Equal(t, test.want, brokenRules(t, err))
			after := utils.Must(model.Query().Count(context.Background(), nil))
			assert.Equal(t, before+utils.If(test.want == nil, 1, 0), after)
		})
	}

	_, err := model.Create(context.Background(), entity.New().Set("title", "Shirt").Set("price", math.NaN()))
	assert.Equal(t, []string{"price:type"}, brokenRules(t, err))
}

func TestUpdateChecksRules(t *testing.T) {
	client := newProductClient(t, nil)
	ctx := context.Background()
	model := utils.Must(client.Model("product"))
	create := func(json string) any { return utils.Must(model.Create(ctx, fromJSON(t, json))) }
	for name, test := range map[string]struct {
		data  string
		want  []string
		stock any
	}{
		"valid":                    {`{"title": "Shoes"}`, nil, int64(10)},
		"other field":              {`{"note": "x"}`, nil, int64(10)},
		"field":                    {`{"title": "ab"}`, []string{"title:min_length"}, int64(10)},
		"$set":                     {`{"$set": {"title": "ab", "stock": -1}}`, []string{"title:min_length", "stock:min"}, int64(10)},
		"field and $set":           {`{"title": "ab", "$set": {"title": "abcdef"}}`, []string{"title:min_length", "title:max_length"}, int64(10)},
		"$clear":                   {`{"$clear": {"stock": true}}`, nil, nil},
		"$add":                     {`{"$add": {"stock": 90}}`, nil, int64(100)},
		"$add too much":            {`{"$add": {"stock": 91}}`, []string{"stock:max"}, int64(10)},
		"$add negative":            {`{"$add": {"stock": -11}}`, []string{"stock:min"}, int64(10)},
		"$add to null":             {`{"$add": {"price": 0.25}}`, []string{"price:min"}, int64(10)},
		"$add to a text":           {`{"$add": {"title": 5}}`, []string{"title:type"}, int64(10)},
		"$add and value":           {`{"stock": 100, "$add": {"stock": 50}}`, []string{"stock:max"}, int64(10)},
		"$add and another mistake": {`{"title": "", "$add": {"stock": 91}}`, []string{"title:min_length", "stock:max"}, int64(10)},
	} {
		t.Run(name, func(t *testing.T) {
			id := create(`{"title": "Shirt", "stock": 10}`)
			_, err := model.Mutation().Where(db.EQ("id", id)).Update(ctx, fromJSON(t, test.data))
			assert.Equal(t, test.want, brokenRules(t, err))
			record := utils.Must(model.Query(db.EQ("id", id)).First(ctx))
			assert.Equal(t, test.stock, record.Get("stock"))
			if test.want != nil {
				assert.Equal(t, "Shirt", record.Get("title"))
			}
		})
	}
}

// Nobody can know the sum, because the value of the expression is not known.
func TestUpdateRefusesAddWithExpression(t *testing.T) {
	ctx := context.Background()
	client := newProductClient(t, nil)
	model := utils.Must(client.Model("product"))
	id := utils.Must(model.Create(ctx, fromJSON(t, `{"title": "Shirt", "stock": 10, "note": "x"}`)))
	for _, data := range []string{
		`{"$add": {"stock": 1}, "$expr": {"stock": "5"}}`,
		`{"stock": 1, "$add": {"stock": 1}, "$expr": {"stock": "5"}}`,
	} {
		_, err := model.Mutation().Where(db.EQ("id", id)).Update(ctx, fromJSON(t, data))
		assert.ErrorContains(t, err, "field stock has validation rules, so $add and $expr cannot be used together", data)
	}
	_, err := model.Mutation().Where(db.EQ("id", id)).
		Update(ctx, fromJSON(t, `{"$add": {"stock": 1}, "$expr": {"note": "'y'"}}`))
	assert.NoError(t, err)
	assert.Equal(t, int64(11), utils.Must(model.Query(db.EQ("id", id)).First(ctx)).Get("stock"))
}

// Go code can give an expression instead of a value, which only the database can read.
func TestExpressionsOfGoCodeAreNotChecked(t *testing.T) {
	ctx := context.Background()
	model := utils.Must(newProductClient(t, nil).Model("product"))
	id := utils.Must(model.Create(ctx, fromJSON(t, `{"title": "Shirt", "stock": 10}`)))
	for want, data := range map[int64]*entity.Entity{
		21: entity.New().Set("stock", sql.Expr("20 + 1")),
		31: entity.New().Set("$set", entity.New().Set("stock", sql.Expr("30 + 1"))),
	} {
		_, err := model.Mutation().Where(db.EQ("id", id)).Update(ctx, data)
		assert.NoError(t, err)
		assert.Equal(t, want, utils.Must(model.Query(db.EQ("id", id)).First(ctx)).Get("stock"))
	}
}

// All records are changed or none.
func TestBulkAddChecksEveryRecord(t *testing.T) {
	ctx := context.Background()
	client := newProductClient(t, nil)
	tx := utils.Must(client.Tx(ctx))
	defer func() { _ = tx.Rollback() }()

	for name, client := range map[string]db.Client{"in a transaction": tx, "alone": newProductClient(t, nil)} {
		t.Run(name, func(t *testing.T) {
			model := utils.Must(client.Model("product"))
			for _, stock := range []int{10, 95, 20} {
				utils.Must(model.Create(ctx, entity.New().Set("title", "Shirt").Set("stock", stock)))
			}
			add := func(amount int) error {
				_, err := model.Mutation().Update(ctx, entity.New().Set("$add", entity.New().Set("stock", amount)))
				return err
			}
			stocks := func() []any {
				records := utils.Must(model.Query().Order("id").Get(ctx))
				return utils.Map(records, func(e *entity.Entity) any { return e.Get("stock") })
			}

			assert.Equal(t, []string{"stock:max"}, brokenRules(t, add(6)))
			assert.Equal(t, []any{int64(10), int64(95), int64(20)}, stocks())
			assert.NoError(t, add(5))
			assert.Equal(t, []any{int64(15), int64(100), int64(25)}, stocks())
		})
	}
}

func TestConcurrentAddsKeepTheLimit(t *testing.T) {
	ctx := context.Background()
	client := newProductClient(t, nil)
	model := utils.Must(client.Model("product"))
	id := utils.Must(model.Create(ctx, entity.New().Set("title", "Shirt").Set("stock", 10)))

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_, _ = utils.Must(client.Model("product")).Mutation().Where(db.EQ("id", id)).
				Update(ctx, entity.New().Set("$add", entity.New().Set("stock", -3)))
		})
	}
	wg.Wait()
	assert.Equal(t, int64(1), utils.Must(model.Query(db.EQ("id", id)).First(ctx)).Get("stock"))
}

// The hooks may correct the data or break a rule.
func TestRulesAreCheckedAfterHooks(t *testing.T) {
	ctx := context.Background()
	change := func(data *entity.Entity) {
		if data.GetString("title") == "correct me" {
			data.Set("title", "Fixed")
		}
		if data.GetString("title") == "Break" {
			data.Set("title", "Too long")
			data.Set("secret", "too long")
		}
	}
	client := newProductClient(t, &db.Hooks{
		PreDBCreate: []db.PreDBCreate{func(_ context.Context, _ *schema.Schema, data *entity.Entity) error {
			change(data)
			return nil
		}},
		PreDBUpdate: []db.PreDBUpdate{func(_ context.Context, _ *schema.Schema, _ *[]*db.Predicate, data *entity.Entity) error {
			change(data)
			return nil
		}},
	})
	model := utils.Must(client.Model("product"))

	id, err := model.Create(ctx, entity.New().Set("title", "correct me").Set("secret", "short"))
	require.NoError(t, err)
	assert.Equal(t, "Fixed", utils.Must(model.Query(db.EQ("id", id)).First(ctx)).Get("title"))

	want := []string{"title:max_length", "secret:max_length"}
	_, err = model.Create(ctx, entity.New().Set("title", "Break").Set("secret", "short"))
	assert.Equal(t, want, brokenRules(t, err))
	_, err = model.Mutation().Where(db.EQ("id", id)).Update(ctx, entity.New().Set("title", "Break").Set("secret", "short"))
	assert.Equal(t, want, brokenRules(t, err))
}

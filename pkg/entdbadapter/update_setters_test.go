package entdbadapter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateRunsSettersOfSetBlock(t *testing.T) {
	model := utils.Must(newProductClient(t, nil).Model("product"))
	const changed = "-changed-by-the-setter"
	for name, test := range map[string]struct {
		data string
		want []string // broken rules
		// the stored value
		secret any
	}{
		"plain":                {`{"secret": "a"}`, nil, "a" + changed},
		"$set":                 {`{"$set": {"secret": "a"}}`, nil, "a" + changed},
		"$set is last":         {`{"secret": "a", "$set": {"secret": "b"}}`, nil, "b" + changed},
		"$set is first":        {`{"$set": {"secret": "b"}, "secret": "a"}`, nil, "a" + changed},
		"other field":          {`{"$set": {"note": "x"}}`, nil, "old" + changed},
		"$clear":               {`{"$clear": {"secret": true}}`, nil, nil},
		"breaks a rule":        {`{"$set": {"secret": "1234567"}}`, []string{"secret:max_length"}, "old" + changed},
		"plain breaks a rule":  {`{"secret": "1234567", "$set": {"secret": "a"}}`, []string{"secret:max_length"}, "old" + changed},
		"longest allowed text": {`{"$set": {"secret": "123456"}}`, nil, "123456" + changed},
	} {
		t.Run(name, func(t *testing.T) {
			id := utils.Must(model.Create(t.Context(), fromJSON(t, `{"title": "Shirt", "secret": "old"}`)))
			_, err := model.Mutation().Where(db.EQ("id", id)).Update(t.Context(), fromJSON(t, test.data))
			assert.Equal(t, test.want, brokenRules(t, err))
			assert.Equal(t, test.secret, utils.Must(model.Query(db.EQ("id", id)).First(t.Context())).Get("secret"))
		})
	}
}

// A setter can have an effect outside of the record.
func TestUpdateRunsSetterOnce(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "page.json"), []byte(`{
		"name": "page", "namespace": "pages", "label_field": "title", "fields": [
			{"type": "string", "name": "title", "label": "Title", "setter":
				"$args.Exist && $db.Exec($context, 'UPDATE counters SET runs = runs + 1') != nil ? $args.Value + '!' : $undefined"}
		]}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "counter.json"), []byte(`{
		"name": "counter", "namespace": "counters", "label_field": "runs", "fields": [
			{"type": "int", "name": "runs", "label": "Runs"}
		]}`), 0o600))
	client, err := NewTestClient(t.TempDir(), utils.Must(schema.NewBuilderFromDir(dir)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	pages, counters := utils.Must(client.Model("page")), utils.Must(client.Model("counter"))
	utils.Must(counters.Create(t.Context(), entity.New().Set("runs", 0)))
	id := utils.Must(pages.Create(t.Context(), entity.New().Set("title", "a")))
	runs := func() any { return utils.Must(counters.Query().First(t.Context())).Get("runs") }
	require.EqualValues(t, 1, runs())

	for i, data := range []string{
		`{"title": "b"}`, `{"$set": {"title": "b"}}`, `{"title": "a", "$set": {"title": "b"}}`,
	} {
		_, err := pages.Mutation().Where(db.EQ("id", id)).Update(t.Context(), fromJSON(t, data))
		require.NoError(t, err)
		assert.EqualValues(t, i+2, runs(), data)
		assert.Equal(t, "b!", utils.Must(pages.Query().First(t.Context())).Get("title"), data)
	}
}

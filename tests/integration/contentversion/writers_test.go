package contentversion

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const nodeSchema = `{"name": "node", "namespace": "nodes", "label_field": "title", "versions": {}, "fields": [
	{"type": "string", "name": "title", "label": "Title"},
	{"type": "string", "name": "parent", "label": "Parent", "optional": true}
]}`

// A hook can delete other records of the same schema before the one of the request.
func TestDeleteWithAHook(t *testing.T) {
	type inHook struct{}
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"node": nodeSchema}))
		a.OnPreDBDelete(func(ctx context.Context, s *schema.Schema, predicates *[]*db.Predicate) error {
			if s.Name != "node" || ctx.Value(inHook{}) != nil {
				return nil
			}
			found, err := db.Builder[*entity.Entity](a.DB(), "node").Where(*predicates...).Get(ctx)
			for _, node := range found {
				if _, err := db.Builder[*entity.Entity](a.DB(), "node").Where(db.EQ("parent", fmt.Sprint(node.ID()))).
					Delete(context.WithValue(ctx, inHook{}, true)); err != nil {
					return err
				}
			}
			return err
		})
		parent := a.create("node", map[string]any{"title": "parent"})
		child := a.create("node", map[string]any{"title": "child", "parent": parent})
		a.ok("PUT", "/api/content/node/"+child, map[string]any{"title": "child 2"})
		a.ok("PUT", "/api/content/node/"+parent, map[string]any{"title": "parent 2"})

		status, answer := a.send("DELETE", "/api/content/node/"+parent+"?base_version=1", nil)
		require.Equal(t, 409, status)
		assert.EqualValues(t, 2, answer["error"].(map[string]any)["data"].(map[string]any)["version"])
		assert.Equal(t, "1 create, 2 update", a.versions("nodes", parent))

		status, answer = a.send("DELETE", "/api/content/node/"+parent+"?base_version=2", nil)
		assert.Equal(t, 200, status, answer)
		assert.Empty(t, a.versions("nodes", parent)+a.versions("nodes", child))
	})
}

// atOnce runs the function several times at once, and returns the errors.
func atOnce(writers, writes int, write func(writer, n int) error) []error {
	mu, group, errs := sync.Mutex{}, sync.WaitGroup{}, []error{}
	for writer := range writers {
		group.Go(func() {
			for n := range writes {
				if err := write(writer, n); err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
			}
		})
	}
	group.Wait()
	return errs
}

// Transactions that write different records do not wait for each other in a circle.
func TestWritersInTransactions(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		if d.config.Driver == "sqlite" {
			t.Skip("SQLite has one transaction that writes")
		}
		a := d.start(t, appDir(t, both))
		assert.Empty(t, atOnce(6, 8, func(writer, n int) error {
			return db.WithTx(a.DB(), t.Context(), func(tx db.Client) error {
				notes := db.Builder[*entity.Entity](tx, "note")
				note, err := notes.Create(t.Context(), entity.New().Set("title", fmt.Sprint(writer, n)))
				if err != nil || n%2 > 0 {
					return err
				}
				_, err = db.Builder[*entity.Entity](tx, "note").Where(db.EQ("id", note.ID())).Update(t.Context(), entity.New().Set("views", n))
				return err
			})
		}))
		created, err := a.DB().Query(t.Context(), "SELECT id FROM notes")
		require.NoError(t, err)
		stored, err := a.DB().Query(t.Context(), "SELECT id FROM _content_versions WHERE table_name = 'notes'")
		require.NoError(t, err)
		assert.Len(t, created, 48)
		assert.Len(t, stored, 48+24)
	})
}

const pageWithCounter = `{"name": "page", "namespace": "pages", "label_field": "title", "versions": {"keep": 4, "exclude": ["views", "likes"]}, "fields": [
	{"type": "string", "name": "title", "label": "Title"},
	{"type": "int", "name": "views", "label": "Views", "optional": true},
	{"type": "int", "name": "likes", "label": "Likes", "optional": true}
]}`

// titles returns the titles in the history of a record, the oldest first, and the number of its
// newest version.
func (i *instance) titles(path string) (titles []string, last int) {
	i.t.Helper()
	for _, item := range i.ok("GET", path+"/versions?limit=100", nil)["items"].([]any) {
		number := int(item.(map[string]any)["number"].(float64))
		last = max(last, number)
		titles = append([]string{i.versionData(path, number)["title"].(string)}, titles...)
	}
	return titles, last
}

// A field that versions do not store can change all the time. That must not remove the states
// that they do store, but the number of the version still tells about every change.
func TestCounter(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"page": pageWithCounter}))
		id := a.create("page", map[string]any{"title": "one"})
		path := "/api/content/page/" + id
		a.ok("PUT", path, map[string]any{"title": "two"})
		for n := range 6 {
			a.ok("PUT", path, map[string]any{"views": n + 1})
		}
		a.ok("PUT", path, map[string]any{"likes": 1})
		assert.Equal(t, "1 create, 2 update, 9 update", a.versions("pages", id))
		status, _ := a.send("PUT", path+"?base_version=8", map[string]any{"title": "late"})
		assert.Equal(t, 409, status)
		for _, pair := range []string{"1?compare=9", "2?compare=9"} {
			assert.Equal(t, []any{"likes", "views"}, a.ok("GET", path+"/versions/"+pair, nil)["not_stored_fields"], pair)
		}

		// A client can still ask for a version that was replaced.
		for _, number := range []int{3, 8, 9} {
			assert.EqualValues(t, 9, a.ok("GET", fmt.Sprintf("%s/versions/%d", path, number), nil)["number"])
		}
		changes := a.ok("GET", path+"/versions/8?compare=9", nil)
		assert.Empty(t, changes["changed"])
		assert.Equal(t, true, changes["not_stored"])
		status, _ = a.send("GET", path+"/versions/10", nil)
		assert.Equal(t, 404, status)

		// A version with another title too is a state of its own.
		assert.Equal(t, "10", a.header("PUT", path+"?base_version=9", map[string]any{"title": "three", "views": 0}, 200))
		a.ok("PUT", path, map[string]any{"views": 1})
		a.ok("PUT", path, map[string]any{"views": 2})
		titles, last := a.titles(path)
		assert.Equal(t, []string{"two", "two", "three", "three"}, titles, "the limit counts the versions")
		assert.Equal(t, 12, last)
		a.ok("PUT", path, map[string]any{"title": "four"})
		titles, _ = a.titles(path)
		assert.Equal(t, []string{"two", "three", "three", "four"}, titles)
		status, _ = a.send("GET", path+"/versions/8", nil)
		assert.Equal(t, 404, status, "the versions around it are gone too")
		assert.Equal(t, []any{"title"}, a.ok("POST", path+"/versions/9/restore", nil)["restored"])
	})
}

// Two processes write the same record, one of them only a field that versions do not store.
func TestCounterOfAnotherProcess(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"page": strings.Replace(pageWithCounter, `"keep": 4, `, "", 1)})
		processes := []*instance{d.start(t, dir), d.start(t, dir)}
		a := processes[0]
		id := a.create("page", map[string]any{"title": "start"})
		path := "/api/content/page/" + id
		expected := []string{"start"}
		for n := range 12 {
			expected = append(expected, fmt.Sprint("title ", n))
		}
		assert.Empty(t, atOnce(2, 12, func(writer, n int) error {
			body := map[string]any{"title": fmt.Sprint("title ", n)}
			if writer == 1 {
				body = map[string]any{"views": n + 1}
			}
			if status, answer := processes[writer].send("PUT", path, body); status != 200 {
				return fmt.Errorf("%d %v", status, answer)
			}
			return nil
		}))

		titles, last := a.titles(path)
		assert.Equal(t, 25, last, "every change has a number")
		states, copies := []string{}, 0
		for i, title := range titles {
			if i > 0 && titles[i-1] == title {
				copies++
				assert.True(t, i < 2 || titles[i-2] != title, "more than one copy of %s", title)
				continue
			}
			states = append(states, title)
		}
		assert.Equal(t, expected, states)
		assert.LessOrEqual(t, copies, len(states))
	})
}

package contentversion

import (
	"fmt"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/writeconflict"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The index of the owner keeps the update itself away from the records of the others.
const itemSchema = `{"name": "item", "namespace": "items", "label_field": "title", "versions": {"keep": 2},
	"db": {"indexes": [{"name": "idx_items_owner", "columns": ["owner"]}]}, "fields": [
		{"type": "string", "name": "title", "label": "Title"},
		{"type": "string", "name": "owner", "label": "Owner"},
		{"type": "relation", "name": "tags", "label": "Tags", "optional": true,
			"relation": {"schema": "tag", "field": "items", "type": "m2m", "owner": true, "optional": true}}
	]}`

// A transaction only locks the versions of its own records, whatever plan the database chooses for
// a small table or for many records. So it does not wait for the others, and it does not fail
// because they have changed: MariaDB refuses to lock a row that is newer than the snapshot.
func TestLocksOfOtherRecords(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		if d.config.Driver == "sqlite" {
			t.Skip("SQLite has one transaction that writes")
		}
		tag := strings.NewReplacer("note", "item").Replace(tagSchema)
		a := d.start(t, appDir(t, map[string]string{"item": itemSchema, "tag": tag}))
		link := []*entity.Entity{entity.New(uuid.MustParse(a.create("tag", map[string]any{"name": "go"})))}
		exec := func(client db.Client, statement string) {
			_, err := client.Exec(t.Context(), statement)
			require.NoError(t, err, statement)
		}
		begin := func() db.Client {
			tx, err := a.DB().Tx(t.Context())
			require.NoError(t, err)
			if d.config.Driver == "mysql" {
				exec(tx, "SET SESSION innodb_lock_wait_timeout = 1")
			}
			return tx
		}
		create := func(client db.Client, owner string, count int) {
			for range count {
				_, err := db.Builder[*entity.Entity](client, "item").Create(t.Context(), entity.New().Set("title", "0").Set("owner", owner).Set("tags", link))
				require.NoError(t, err)
			}
		}

		// Records from before the versions were turned on.
		old := make([]string, 1000)
		for i := range old {
			old[i] = "('" + uuid.NewString() + "', 'old', 'old')"
		}
		exec(a.DB(), "INSERT INTO items (id, title, owner) VALUES "+strings.Join(old, ", "))

		for _, others := range []string{"saved", "waiting"} {
			for _, count := range []int{1, 60} {
				if d.config.Driver == "mysql" {
					exec(a.DB(), "ANALYZE TABLE items, items_tags, _content_versions")
				}
				waiting, own := begin(), begin()
				if others == "waiting" {
					create(waiting, "waiting", 1)
				}
				create(own, "own", count)
				if others == "saved" {
					create(a.DB(), "saved", 1)
				}

				err, items := error(nil), db.Builder[*entity.Entity](own, "item").Where(db.EQ("owner", "own"))
				for n := 1; n <= 3 && err == nil; n++ { // more than the limit, so that old versions are deleted
					_, err = items.Update(t.Context(), entity.New().Set("title", fmt.Sprint(n)))
				}
				if err == nil {
					_, err = items.Delete(t.Context())
				}
				assert.NoError(t, err, "%d records, others %s", count, others)
				_ = own.Rollback()
				_ = waiting.Rollback()
				exec(a.DB(), "DELETE FROM _content_versions")
			}
		}
	})
}

// Two transactions change the same record, and one of them has read something before the other one
// was committed. MariaDB can refuse the second change, then the answer is a conflict.
func TestSameRecordWithOldSnapshot(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		if d.config.Driver == "sqlite" {
			t.Skip("SQLite has one transaction that writes")
		}
		a := d.start(t, appDir(t, both))
		id := a.create("note", map[string]any{"title": "a"})
		update := func(client db.Client, title string) error {
			_, err := db.Builder[*entity.Entity](client, "note").Where(db.EQ("id", id)).Update(t.Context(), entity.New().Set("title", title))
			return err
		}

		tx, err := a.DB().Tx(t.Context())
		require.NoError(t, err)
		_, err = db.Builder[*entity.Entity](tx, "note").Count(t.Context())
		require.NoError(t, err)
		require.NoError(t, update(a.DB(), "b"))
		if err = update(tx, "c"); err == nil {
			require.NoError(t, tx.Commit())
			assert.Equal(t, "1 create, 2 update, 3 update", a.versions("notes", id))
			return
		}

		_ = tx.Rollback()
		assert.Equal(t, "mysql", d.config.Driver, "%v", err)
		assert.Equal(t, 409, errors.From(err).Status, "%v", err)
		assert.Equal(t, writeconflict.Message, errors.From(err).Message)
		assert.Equal(t, "1 create, 2 update", a.versions("notes", id))
	})
}

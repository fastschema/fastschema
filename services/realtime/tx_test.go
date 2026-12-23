package realtimeservice_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	rs "github.com/fastschema/fastschema/services/realtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// eventSerializer sends "<event> <name>".
type eventSerializer struct{}

func (eventSerializer) Serialize(data any) ([]byte, error) {
	switch data := data.(type) {
	case *rs.RealtimeCreateData:
		return []byte("create " + data.Data.GetString("name")), nil
	case *rs.RealtimeUpdateData:
		return []byte("update " + data.UpdateData.GetString("name")), nil
	case *rs.RealtimeDeleteData:
		return []byte("delete"), nil
	}
	return nil, errors.New("unknown event")
}

func TestEventsAreSentAfterCommit(t *testing.T) {
	app, service := createTestApp(t)
	client := newMockWSClient()
	service.AddClient(client, "content.blog", eventSerializer{})
	ctx := context.Background()
	create := func(client db.Client, name string) any {
		return utils.Must(utils.Must(client.Model("blog")).Create(ctx, entity.New().Set("name", name)))
	}
	received := func(count int) []string {
		events := []string{}
		timeout := time.After(5 * time.Second)
		for len(events) < count {
			select {
			case message := <-client.message:
				events = append(events, string(message))
			case <-timeout:
				require.FailNow(t, "missing events", "got %v", events)
			}
		}
		return events
	}
	nothing := func(when string) {
		select {
		case message := <-client.message:
			assert.Fail(t, "event sent "+when, string(message))
		case <-time.After(200 * time.Millisecond):
		}
	}

	create(app.db, "alone")
	assert.Equal(t, []string{"create alone"}, received(1))

	require.NoError(t, db.WithTx(app.db, ctx, func(tx db.Client) error {
		id := create(tx, "first")
		blog := utils.Must(tx.Model("blog"))
		utils.Must(blog.Mutation().Where(db.EQ("id", id)).Update(ctx, entity.New().Set("name", "changed")))
		utils.Must(blog.Mutation().Where(db.EQ("id", id)).Delete(ctx))

		// Only the work of the savepoint is undone.
		assert.Error(t, db.WithTx(tx, ctx, func(tx db.Client) error {
			create(tx, "undone")
			return errors.New("undo")
		}))
		require.NoError(t, db.WithTx(tx, ctx, func(tx db.Client) error {
			create(tx, "nested")
			return nil
		}))
		nothing("before the commit")
		return nil
	}))
	assert.ElementsMatch(t, []string{"create first", "update changed", "delete", "create nested"}, received(4))
	nothing("for an undone savepoint")

	assert.Error(t, db.WithTx(app.db, ctx, func(tx db.Client) error {
		create(tx, "rolled back")
		return errors.New("rollback")
	}))
	nothing("after a rollback")
}

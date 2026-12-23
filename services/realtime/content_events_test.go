package realtimeservice_test

import (
	"encoding/json"
	"fmt"
	"net/url"
	"testing"
	"time"

	fhws "github.com/fasthttp/websocket"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// subscribe returns a function that returns the next event.
func subscribe(t *testing.T, address, query string) func() string {
	t.Helper()
	conn, resp, err := fhws.DefaultDialer.Dial(address+"?"+query, nil)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
	// The answer tells that the subscription is active.
	require.NoError(t, conn.WriteMessage(fhws.TextMessage, []byte("ready")))
	next := func() string {
		_, message, err := conn.ReadMessage()
		if err != nil {
			return err.Error()
		}
		return string(message)
	}
	require.Equal(t, "ready", next())
	return next
}

func TestRealtimeContentOfOneRecord(t *testing.T) {
	app, _, address := createTestAppAndListen(t)
	defer func() { assert.NoError(t, app.restResolver.Server().Shutdown()) }()
	model := utils.Must(app.DB().Model("blog"))
	ids := []any{}
	for i := range 3 {
		ids = append(ids, utils.Must(model.Create(t.Context(), entity.New().Set("name", fmt.Sprint("blog ", i)))))
	}

	update := subscribe(t, address, fmt.Sprintf("schema=blog&event=update&id=%v", ids[1]))
	remove := subscribe(t, address, fmt.Sprintf("schema=blog&event=delete&id=%v", ids[1]))
	all := subscribe(t, address, fmt.Sprintf("schema=blog&id=%v", ids[1]))

	_, err := model.Mutation().Where(db.In("id", ids)).Update(t.Context(), entity.New().Set("name", "updated"))
	require.NoError(t, err)
	want := fmt.Sprintf(`{"event":"update","data":{"id":%v,"name":"updated"}}`, ids[1])
	assert.JSONEq(t, want, withoutTimes(t, update()))
	assert.JSONEq(t, want, withoutTimes(t, all()))

	_, err = model.Mutation().Where(db.In("id", ids)).Delete(t.Context())
	require.NoError(t, err)
	want = fmt.Sprintf(`{"event":"delete","data":{"id":%v,"name":"updated"}}`, ids[1])
	assert.JSONEq(t, want, withoutTimes(t, remove()))
	assert.JSONEq(t, want, withoutTimes(t, all()))
}

// withoutTimes removes the times and the empty fields of the record.
func withoutTimes(t *testing.T, message string) string {
	t.Helper()
	var event eventSingleData
	require.NoError(t, json.Unmarshal([]byte(message), &event), message)
	for key, value := range event.Data {
		if key != "id" && key != "name" || value == nil {
			delete(event.Data, key)
		}
	}
	return string(utils.Must(json.Marshal(event)))
}

func TestRealtimeContentWithUUID(t *testing.T) {
	app, _, address := createTestAppAndListen(t)
	defer func() { assert.NoError(t, app.restResolver.Server().Shutdown()) }()
	model := utils.Must(app.DB().Model("user"))
	ids := []any{}
	for i := range 2 {
		ids = append(ids, utils.Must(model.CreateFromJSON(t.Context(), fmt.Sprintf(
			`{"username": "user%d", "password": "secret", "provider": "local"}`, i,
		))))
	}
	update := subscribe(t, address, fmt.Sprintf("schema=user&event=update&id=%v&select=username", ids[1]))
	remove := subscribe(t, address, "schema=user&event=delete&select=username")
	removeAll := subscribe(t, address, "schema=user&event=delete")

	// The event of the other user must not arrive.
	for i, id := range ids {
		_, err := model.Mutation().Where(db.EQ("id", id)).Update(t.Context(), entity.New().Set("username", fmt.Sprint("new", i)))
		require.NoError(t, err)
	}
	assert.JSONEq(t, fmt.Sprintf(`{"event":"update","data":{"id":"%v","username":"new1"}}`, ids[1]), update())

	_, err := model.Mutation().Where(db.EQ("id", ids[1])).Delete(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, fmt.Sprintf(`{"event":"delete","data":[{"id":"%v","username":"new1"}]}`, ids[1]), remove())
	message := removeAll()
	assert.Contains(t, message, "new1")
	assert.NotContains(t, message, "password")
}

func TestRealtimeContentInvalidID(t *testing.T) {
	app, _, address := createTestAppAndListen(t)
	defer func() { assert.NoError(t, app.restResolver.Server().Shutdown()) }()
	conn, resp, err := fhws.DefaultDialer.Dial(address+"?schema=blog&id="+url.QueryEscape("5 or 1"), nil)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	defer func() { _ = conn.Close() }()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, _, err = conn.ReadMessage()
	assert.ErrorContains(t, err, "invalid id")
}

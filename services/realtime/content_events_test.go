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
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// subscribe returns a function that returns the next event.
func subscribe(t testing.TB, address, query string) func() string {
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

func TestRealtimeContentOfHiddenSchemas(t *testing.T) {
	app, _, address := createTestAppAndListen(t)
	defer func() { assert.NoError(t, app.restResolver.Server().Shutdown()) }()
	for _, name := range []string{fs.WebhookSchema, fs.WebhookDeliverySchema, "_auth_issuer"} {
		conn, resp, err := fhws.DefaultDialer.Dial(address+"?schema="+name, nil)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
		_, _, err = conn.ReadMessage()
		assert.ErrorContains(t, err, "schema not found: "+name)
		require.NoError(t, conn.Close())
	}
}

// A client must not see deleted records that its filter excludes.
func TestRealtimeDeleteFilter(t *testing.T) {
	app, _, address := createTestAppAndListen(t)
	defer func() { assert.NoError(t, app.restResolver.Server().Shutdown()) }()
	model := utils.Must(app.DB().Model("user"))
	role := utils.Must(utils.Must(app.DB().Model("role")).Create(t.Context(), entity.New().Set("name", "editor")))
	ids := []any{}
	for i := range 4 {
		user := entity.New().Set("username", fmt.Sprint("user", i)).Set("password", "secret").Set("provider", "local")
		if i%2 == 1 {
			user.Set("roles", []*entity.Entity{entity.New(role)})
		}
		ids = append(ids, utils.Must(model.Create(t.Context(), user)))
	}

	base := "schema=user&select=username&filter="
	byName := subscribe(t, address, base+url.QueryEscape(`{"username": {"$like": "user1%"}}`))
	byRole := subscribe(t, address, base+url.QueryEscape(`{"roles.name": "editor"}`)+"&event=delete")
	byID := subscribe(t, address, base+url.QueryEscape(`{"username": "other"}`)+fmt.Sprintf("&id=%v", ids[0]))
	event := func(indexes ...int) string {
		data := utils.Map(indexes, func(i int) map[string]any {
			return map[string]any{"id": ids[i], "username": fmt.Sprint("user", i)}
		})
		return string(utils.Must(json.Marshal(map[string]any{"event": "delete", "data": data})))
	}

	_, err := model.Mutation().Where(db.In("id", ids[:2])).Delete(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, event(1), byName())
	assert.JSONEq(t, event(1), byRole())

	// The same in a transaction, where other connections still see the records.
	require.NoError(t, db.WithTx(app.DB(), t.Context(), func(tx db.Client) error {
		_, err := utils.Must(tx.Model("user")).Mutation().Where(db.In("id", ids[2:])).Delete(t.Context())
		return err
	}))
	assert.JSONEq(t, event(3), byRole())

	// The next event is the first one for this client.
	other := utils.Must(model.CreateFromJSON(t.Context(), `{"username": "other", "password": "secret", "provider": "local"}`))
	_, err = model.Mutation().Where(db.EQ("id", other)).Delete(t.Context())
	require.NoError(t, err)
	_ = utils.Must(model.Create(t.Context(), entity.New().Set("id", ids[0]).
		Set("username", "other").Set("password", "secret").Set("provider", "local")))
	assert.Contains(t, byID(), `"create"`)
}

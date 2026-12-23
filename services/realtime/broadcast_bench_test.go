package realtimeservice_test

import (
	"fmt"
	"testing"
	"time"

	fhws "github.com/fasthttp/websocket"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/require"
)

// BenchmarkContentEvent measures an update of a record until 50 clients with the
// same subscription have the event.
func BenchmarkContentEvent(b *testing.B) {
	app, _, address := createTestAppAndListen(b)
	defer func() { _ = app.restResolver.Server().Shutdown() }()
	model := utils.Must(app.DB().Model("blog"))
	id := utils.Must(model.Create(b.Context(), entity.New().Set("name", "blog")))

	conns := make([]*fhws.Conn, 50)
	for i := range conns {
		conn, resp, err := fhws.DefaultDialer.Dial(address+"?schema=blog&event=update&select=name", nil)
		require.NoError(b, err)
		require.NoError(b, resp.Body.Close())
		defer func() { _ = conn.Close() }()
		require.NoError(b, conn.SetReadDeadline(time.Now().Add(time.Minute)))
		// The answer tells that the subscription is active.
		require.NoError(b, conn.WriteMessage(fhws.TextMessage, []byte("ready")))
		_, _, err = conn.ReadMessage()
		require.NoError(b, err)
		conns[i] = conn
	}

	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		_, err := model.Mutation().Where(db.EQ("id", id)).Update(b.Context(), entity.New().Set("name", fmt.Sprint(i)))
		require.NoError(b, err)
		for _, conn := range conns {
			_, _, err := conn.ReadMessage()
			require.NoError(b, err)
		}
	}
}

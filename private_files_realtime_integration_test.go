package fastschema_test

import (
	"net/http"
	"testing"
	"time"

	fhws "github.com/fasthttp/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Everybody who listens gets the same message, and the right to listen is not the right
// to read the record, so an event has no link.
func TestPrivateFileLinksAreNotInEvents(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	header := http.Header{"Authorization": {"Bearer " + a.user}}
	conn, resp, err := fhws.DefaultDialer.Dial("ws://"+a.listen()+"/api/realtime/content?schema=file", header)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
	next := func() string {
		_, message, err := conn.ReadMessage()
		require.NoError(t, err)
		return string(message)
	}
	// The answer tells that the subscription is active.
	require.NoError(t, conn.WriteMessage(fhws.TextMessage, []byte("ready")))
	require.Equal(t, "ready", next())

	id := a.uploadFile("?disk=documents", "notes.txt", "Some notes")["id"].(string)
	for _, step := range []struct {
		event, method string
		data          map[string]any
	}{{event: "create"}, {"update", "PUT", map[string]any{"name": "other.txt"}}, {"delete", "DELETE", nil}} {
		if step.method != "" {
			require.Equal(t, 200, a.send(step.method, "/api/content/file/"+id, a.user, step.data).status)
		}
		// The next change waits for the event, which reads the record after the change.
		message := next()
		assert.Contains(t, message, `"event":"`+step.event+`"`)
		assert.Contains(t, message, id)
		assert.NotContains(t, message, "signature")
		assert.NotContains(t, message, "/file/content/")
	}
}

func TestPrivateFileLinksAfterReload(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	file := a.uploadFile("?disk=documents", "notes.txt", "Some notes")
	require.NoError(t, a.Reload(t.Context(), nil))
	assert.Equal(t, "Some notes", a.open(file["url"].(string)).body)
	resp := a.send("GET", "/api/content/file/"+file["id"].(string), a.user, nil)
	assert.Equal(t, "Some notes", a.open(resp.text("url")).body)
	assert.Equal(t, "documents", a.uploadFile("?disk=documents", "more.txt", "More")["disk"])
}

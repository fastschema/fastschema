package fastschema_test

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShutdownWaitsForDownloads(t *testing.T) {
	app := startApp(t, &fs.Config{ShutdownTimeout: 20, StorageConfig: &fs.StorageConfig{Disks: []*fs.DiskConfig{
		{Name: "documents", Driver: "local", Root: "./documents", Private: true},
	}}}, 0)
	// More than the buffers of a connection, so the app waits for the client.
	const size = 32 << 20
	require.NoError(t, os.WriteFile(filepath.Join(app.Disk().Root(), "big.bin"), make([]byte, size), 0600))
	user, err := db.Create[*fs.User](t.Context(), app.DB(), fs.Map{"username": "user", "provider": "local"})
	require.NoError(t, err)
	file, err := db.Create[*fs.File](t.Context(), app.DB(), fs.Map{
		"disk": "documents", "name": "big.bin", "path": "big.bin", "type": "video/mp4", "size": size, "owner_id": user.ID,
	})
	require.NoError(t, err)
	link, err := app.FileURL(file, false)
	require.NoError(t, err)
	parsed, err := url.Parse(link)
	require.NoError(t, err)

	resp, err := http.Get("http://" + app.address + parsed.RequestURI())
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, 200, resp.StatusCode)

	stopped := make(chan error, 1)
	go func() { stopped <- app.Shutdown() }()
	select {
	case err := <-stopped:
		require.FailNow(t, "the app stopped during the download", "%v", err)
	case <-time.After(300 * time.Millisecond):
	}
	n, err := io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	assert.Equal(t, int64(size), n)
	assert.NoError(t, <-stopped)
	assert.NoError(t, <-app.stopped)
	assert.NoError(t, os.Remove(filepath.Join(app.Disk().Root(), "big.bin")), "the file must be closed")
}

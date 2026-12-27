package entdbadapter

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// silentServer accepts connections and never answers.
func silentServer(t *testing.T) (port string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	stop := make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		_ = listener.Close()
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				<-stop
				_ = conn.Close()
			}()
		}
	}()
	_, port, err = net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	return port
}

func TestHasTableFollowsItsContext(t *testing.T) {
	clients := map[string]func(t *testing.T) *db.Config{
		"pgx":   func(t *testing.T) *db.Config { return &db.Config{Host: "127.0.0.1", Port: silentServer(t)} },
		"mysql": func(t *testing.T) *db.Config { return &db.Config{Host: "127.0.0.1", Port: silentServer(t)} },
		// Another connection has locked the file, also for readers.
		"sqlite": func(t *testing.T) *db.Config {
			config := &db.Config{Driver: "sqlite", Name: filepath.Join(t.TempDir(), "locked.db"), SQLiteJournalMode: "delete"}
			other, err := openSQLite(config)
			require.NoError(t, err)
			t.Cleanup(func() { _ = other.Close() })
			conn, err := other.Conn(t.Context())
			require.NoError(t, err)
			t.Cleanup(func() { _ = conn.Close() })
			_, err = conn.ExecContext(t.Context(), "BEGIN EXCLUSIVE")
			require.NoError(t, err)
			return config
		},
	}
	for driver, newConfig := range clients {
		t.Run(driver, func(t *testing.T) {
			t.Parallel()
			config := newConfig(t)
			config.Driver, config.MigrationMode, config.MigrationDir = driver, "manual", t.TempDir()
			client, err := NewClient(config, utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...)))
			require.NoError(t, err)
			t.Cleanup(func() { _ = client.Close() })
			adapter, ok := client.(*Adapter)
			require.True(t, ok)

			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				_, err := adapter.HasTable(ctx, "roles")
				result <- err
			}()
			select {
			case err := <-result:
				assert.Error(t, err)
			case <-time.After(5 * time.Second): // SQLite itself gives up after 10 seconds
				t.Error("HasTable goes on after the end of its context")
			}
		})
	}
}

func TestHasTable(t *testing.T) {
	client, err := NewTestClient(t.TempDir(), utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	adapter, ok := client.(*Adapter)
	require.True(t, ok)
	for name, expected := range map[string]bool{"roles": true, "role": false, "roles' OR '1'='1": false} {
		exists, err := adapter.HasTable(t.Context(), name)
		require.NoError(t, err)
		assert.Equal(t, expected, exists, name)
	}
}

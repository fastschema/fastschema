package entdbadapter

import (
	"context"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConnectionPool(t *testing.T) {
	sb := utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...))
	create := func(t *testing.T, config *db.Config) db.Client {
		config.MigrationDir = t.TempDir()
		client, err := NewEntClient(config, sb)
		require.NoError(t, err)
		t.Cleanup(func() { _ = client.Close() })
		return client
	}
	limit := func(client db.Client) int { return client.DB().Stats().MaxOpenConnections }

	t.Run("limit", func(t *testing.T) {
		for _, tt := range []struct {
			driver     string
			configured int
			expected   int
		}{
			{"pgx", 0, defaultMaxOpenConns},
			{"mysql", 0, defaultMaxOpenConns},
			{"pgx", 7, 7},
			{"mysql", -1, 0}, // 0 means no limit in database/sql.
			{"sqlite", 0, 0}, // There is no server that could run out of connections.
			{"sqlite", 7, 7},
		} {
			// The manual mode does not connect to the database.
			client := create(t, &db.Config{
				Driver: tt.driver, Name: ":memory:_" + utils.RandomString(10), Host: "localhost", Port: "1",
				MigrationMode: "manual", MaxOpenConns: tt.configured,
			})
			assert.Equal(t, tt.expected, limit(client), "%s %d", tt.driver, tt.configured)
		}
	})

	t.Run("reload keeps the limit", func(t *testing.T) {
		client := create(t, &db.Config{Driver: "sqlite", Name: ":memory:_" + utils.RandomString(10), MaxOpenConns: 7})
		client = utils.Must(client.Reload(context.Background(), sb, nil, false))
		assert.Equal(t, 7, limit(client))

		// Applications could set the limit only this way.
		client.DB().SetMaxOpenConns(3)
		client = utils.Must(client.Reload(context.Background(), sb, nil, false))
		assert.Equal(t, 3, limit(client))
		client.DB().SetMaxOpenConns(0)
		client = utils.Must(client.Reload(context.Background(), sb, nil, false))
		assert.Equal(t, 0, limit(client))
		require.NoError(t, client.Close())
	})

	t.Run("a failed query returns its connection", func(t *testing.T) {
		client := create(t, &db.Config{Driver: "sqlite", Name: ":memory:_" + utils.RandomString(10)})
		_, err := client.Exec(context.Background(), "CREATE TABLE broken (value integer)")
		require.NoError(t, err)
		// SQLite stores any value in a column, but the driver cannot scan this one.
		_, err = client.Exec(context.Background(), "INSERT INTO broken VALUES ('text'), ('text')")
		require.NoError(t, err)
		_, err = client.Query(context.Background(), "SELECT value FROM broken")
		require.Error(t, err)
		assert.Zero(t, client.DB().Stats().InUse)
	})
}

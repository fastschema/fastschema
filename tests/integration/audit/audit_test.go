package audit

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	activityservice "github.com/fastschema/fastschema/services/activity"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testApp struct{ client db.Client }

func (a *testApp) DB() db.Client         { return a.client }
func (a *testApp) Logger() logger.Logger { return logger.CreateMockLogger(true) }

type createClient func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient

func TestSQLite(t *testing.T) {
	runTests(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
		return h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "audit.db"), migrationDir, sb)
	})
}

func TestMySQL(t *testing.T) {
	for _, cfg := range h.MysqlConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			runTests(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewMySQLClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

func TestPostgres(t *testing.T) {
	for _, cfg := range h.PostgresConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			runTests(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewPostgresClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

func runTests(t *testing.T, create createClient) {
	errRollback := errors.New("rollback")
	setup := func(t *testing.T) (client db.Client, audited func(name string) int) {
		sb := u.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...))
		client = create(t, sb, t.TempDir()).C
		service := activityservice.New(&testApp{client})
		hooks := &db.Hooks{
			PostDBCreate: []db.PostDBCreate{service.CaptureCreateHook},
			PostDBUpdate: []db.PostDBUpdate{service.CaptureUpdateHook},
			PostDBDelete: []db.PostDBDelete{service.CaptureDeleteHook},
		}
		client.Config().Hooks = func() *db.Hooks { return hooks }
		return client, func(name string) int {
			rows, err := db.Builder[*fs.Activity](client).Where(db.EQ("schema_name", "role")).Get(context.Background())
			require.NoError(t, err)
			return len(u.Filter(rows, func(row *fs.Activity) bool {
				return assert.ObjectsAreEqual(name, u.Must(entity.NewEntityFromJSON(row.Changes)).GetString("name"))
			}))
		}
	}
	createRole := func(ctx context.Context, client db.Client, name string) error {
		_, err := db.Create[*fs.Role](ctx, client, entity.New().Set("name", name))
		return err
	}
	exists := func(t *testing.T, client db.Client, name string) bool {
		return u.Must(db.Builder[*fs.Role](client).Where(db.EQ("name", name)).Count(context.Background())) == 1
	}

	t.Run("activity belongs to the transaction", func(t *testing.T) {
		client, audited := setup(t)
		require.NoError(t, createRole(context.Background(), client, "direct"))
		assert.Equal(t, 1, audited("direct"))

		require.NoError(t, db.WithTx(client, context.Background(), func(tx db.Client) error {
			return createRole(context.Background(), tx, "committed")
		}))
		assert.Equal(t, 1, audited("committed"))

		assert.ErrorIs(t, db.WithTx(client, context.Background(), func(tx db.Client) error {
			require.NoError(t, createRole(context.Background(), tx, "rolled back"))
			return errRollback
		}), errRollback)
		assert.False(t, exists(t, client, "rolled back"))
		assert.Equal(t, 0, audited("rolled back"))

		require.NoError(t, db.WithTx(client, context.Background(), func(tx db.Client) error {
			assert.ErrorIs(t, db.WithTx(tx, context.Background(), func(tx db.Client) error {
				require.NoError(t, createRole(context.Background(), tx, "inner"))
				return errRollback
			}), errRollback)
			return createRole(context.Background(), tx, "outer")
		}))
		assert.Equal(t, 0, audited("inner"))
		assert.Equal(t, 1, audited("outer"))
	})

	// Every transaction holds a connection. If the activity needs another one,
	// transactions that use up the pool wait for each other forever.
	t.Run("transactions use one connection", func(t *testing.T) {
		client, audited := setup(t)
		size := 5
		if client.Dialect() == "sqlite3" {
			size = 1 // SQLite has only one writer.
		}
		client.DB().SetMaxOpenConns(size)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		started, start, done := make(chan struct{}, size), make(chan struct{}), make(chan error, size)
		for i := range size {
			go func() {
				done <- db.WithTx(client, ctx, func(tx db.Client) error {
					if _, err := tx.Query(ctx, "SELECT 1"); err != nil {
						return err
					}
					started <- struct{}{}
					<-start
					return createRole(ctx, tx, fmt.Sprintf("role %d", i))
				})
			}()
		}
		for range size {
			<-started
		}
		close(start)
		for range size {
			assert.NoError(t, <-done)
		}
		for i := range size {
			assert.Equal(t, 1, audited(fmt.Sprintf("role %d", i)))
		}
	})

	t.Run("a failed activity does not fail the transaction", func(t *testing.T) {
		client, _ := setup(t)
		_, err := client.Exec(context.Background(), "DROP TABLE _activities")
		require.NoError(t, err)
		require.NoError(t, db.WithTx(client, context.Background(), func(tx db.Client) error {
			if err := createRole(context.Background(), tx, "first"); err != nil {
				return err
			}
			return createRole(context.Background(), tx, "second")
		}))
		assert.True(t, exists(t, client, "first"))
		assert.True(t, exists(t, client, "second"))
	})
}

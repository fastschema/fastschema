package entdbadapter

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/require"
)

// Requests that write at the same time must wait for each other.
func TestSQLiteConcurrentTransactions(t *testing.T) {
	client, err := NewClient(&db.Config{
		Driver: "sqlite", Name: filepath.Join(t.TempDir(), "test.db"), MigrationDir: t.TempDir(),
	}, utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	const writers = 20
	ctx := context.Background()
	errs := make(chan error, writers)
	for range writers {
		go func() {
			errs <- db.WithTx(client, ctx, func(tx db.Client) error {
				roles, err := tx.Model("role")
				if err != nil {
					return err
				}
				if _, err := roles.Query().Count(ctx); err != nil {
					return err
				}
				_, err = roles.Create(ctx, entity.New().Set("name", utils.RandomString(12)))
				return err
			})
		}()
	}
	for range writers {
		require.NoError(t, <-errs)
	}
	require.Equal(t, writers, utils.Must(utils.Must(client.Model("role")).Query().Count(ctx)))
}

// A transaction must not keep others from writing before it is used.
func TestSQLiteUnusedTransaction(t *testing.T) {
	ctx := context.Background()
	client := newBlogClient(t)
	insert := "INSERT INTO sections (name) VALUES ('a')"

	for _, end := range []func(db.Client) error{db.Client.Commit, db.Client.Rollback} {
		tx, err := client.Tx(ctx)
		require.NoError(t, err)
		_, err = client.Exec(ctx, insert)
		require.NoError(t, err)
		require.NoError(t, end(tx))
		require.ErrorIs(t, end(tx), sql.ErrTxDone)
		_, err = tx.Exec(ctx, insert)
		require.ErrorIs(t, err, sql.ErrTxDone)
	}

	// The first statement begins it.
	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, insert)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.ErrorIs(t, tx.Commit(), sql.ErrTxDone)
	require.Equal(t, 2, utils.Must(utils.Must(client.Model("section")).Query().Count(ctx)))
}

// Reading must not wait until a transaction that writes is finished.
func TestSQLiteReadWhileWriting(t *testing.T) {
	ctx := context.Background()
	client := newBlogClient(t)
	insert := "INSERT INTO sections (name) VALUES ('a')"
	_, err := client.Exec(ctx, insert)
	require.NoError(t, err)

	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, insert)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	count := func() int {
		return utils.Must(utils.Must(client.Model("section")).Query().Count(ctx))
	}
	require.Equal(t, 1, count())
	require.NoError(t, tx.Commit())
	require.Equal(t, 2, count())
}

func TestSQLiteJournalMode(t *testing.T) {
	for configured, expected := range map[string]string{"": "wal", "DELETE": "delete", "wal": "wal"} {
		// The mode can be changed for an existing file.
		config := &db.Config{
			Driver: "sqlite", Name: filepath.Join(t.TempDir(), "test.db"), MigrationDir: t.TempDir(),
		}
		for _, mode := range []string{"wal", configured} {
			config.SQLiteJournalMode = mode
			client, err := NewClient(config, utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...)))
			require.NoError(t, err)
			if mode == configured {
				var actual string
				require.NoError(t, client.DB().QueryRow("PRAGMA journal_mode").Scan(&actual))
				require.Equal(t, expected, actual)
			}
			require.NoError(t, client.Close())
		}
	}

	_, err := NewClient(
		&db.Config{Driver: "sqlite", Name: filepath.Join(t.TempDir(), "test.db"), SQLiteJournalMode: "off"},
		utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...)),
	)
	require.ErrorContains(t, err, "off")
}

func TestSQLiteCacheSize(t *testing.T) {
	builder := utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...))
	for _, name := range []string{filepath.Join(t.TempDir(), "test.db"), ":memory:cache_size"} {
		for configured, expected := range map[int]int{0: -2000, 16: -16384} {
			client, err := NewClient(&db.Config{
				Driver: "sqlite", Name: name, MigrationDir: t.TempDir(), SQLiteCacheSize: configured,
			}, builder)
			require.NoError(t, err)
			var actual int
			require.NoError(t, client.DB().QueryRow("PRAGMA cache_size").Scan(&actual))
			require.Equal(t, expected, actual, name)
			require.NoError(t, client.Close())
		}
	}

	_, err := NewClient(&db.Config{Driver: "sqlite", Name: ":memory:", SQLiteCacheSize: -1}, builder)
	require.ErrorContains(t, err, "cache size")
}

// SQLite reads the whole table if the condition is only the name of the column.
func TestSQLiteBooleanPredicateUsesIndex(t *testing.T) {
	ctx := context.Background()
	client := newBlogClient(t)
	for _, statement := range []string{
		"CREATE TABLE flags (id integer PRIMARY KEY, active bool)",
		"CREATE INDEX flags_active ON flags (active)",
	} {
		_, err := client.Exec(ctx, statement)
		require.NoError(t, err)
	}

	for _, predicate := range []*db.Predicate{
		db.EQ("active", true), db.EQ("active", false), db.NEQ("active", true), db.NEQ("active", false),
	} {
		selector := entsql.Dialect(client.Dialect()).Select("*").From(entsql.Table("flags"))
		selector.Where(createBoolPredicate(client.Dialect(), predicate)(selector))
		query, args := selector.Query()
		require.Empty(t, args)
		plan, err := client.Query(ctx, "EXPLAIN QUERY PLAN "+query)
		require.NoError(t, err)
		require.Len(t, plan, 1)
		require.Contains(t, plan[0].GetString("detail"), "SEARCH flags USING", query)
	}

	require.Nil(t, createBoolPredicate("postgres", db.EQ("active", true)))
	require.Nil(t, createBoolPredicate("sqlite3", db.EQ("active", 1)))
	require.Nil(t, createBoolPredicate("sqlite3", db.Null("active", true)))
}

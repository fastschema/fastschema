package entdbadapter

import (
	"context"
	"fmt"
	"time"

	"entgo.io/ent/dialect"
)

// hasTableTimeout is for callers without a limit of their own. They often ask because
// another statement has failed, so the database may not answer at all.
const hasTableTimeout = 10 * time.Second

// hasTableQueries find a table of the current schema, also if the user must not read it.
var hasTableQueries = map[string]string{
	dialect.SQLite:   "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?",
	dialect.MySQL:    "SELECT COUNT(*) FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?",
	dialect.Postgres: "SELECT COUNT(*) FROM pg_catalog.pg_tables WHERE schemaname = CURRENT_SCHEMA() AND tablename = $1",
}

// HasTable tells a missing table from one that cannot be read. It returns when the
// context ends. The driver for migrations does not: it reads the version of the database
// without a context.
func (d *Adapter) HasTable(ctx context.Context, name string) (bool, error) {
	query, ok := hasTableQueries[d.Dialect()]
	if !ok {
		return false, fmt.Errorf("unsupported dialect: %v", d.Dialect())
	}

	ctx, cancel := context.WithTimeout(ctx, hasTableTimeout)
	defer cancel()
	count := 0
	if err := d.DB().QueryRowContext(ctx, query, name).Scan(&count); err != nil {
		return false, fmt.Errorf("looking for the table %s: %w", name, err)
	}

	return count > 0, nil
}

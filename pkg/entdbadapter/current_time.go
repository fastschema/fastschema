package entdbadapter

import "entgo.io/ent/dialect"

// CurrentTimeSQL has the expressions for the milliseconds since 1970 by the clock of the
// database. The clocks of several instances of an app can differ.
var CurrentTimeSQL = map[string]string{
	dialect.SQLite:   "CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER)",
	dialect.MySQL:    "CAST(UNIX_TIMESTAMP(NOW(3)) * 1000 AS SIGNED)",
	dialect.Postgres: "CAST(EXTRACT(EPOCH FROM clock_timestamp()) * 1000 AS BIGINT)",
}

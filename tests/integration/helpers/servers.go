package helpers

import (
	"os"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/schema"
)

// Newest returns the newest version of each kind of server. CI has many versions, and with all
// of them a package can need more time than it has. A test needs all versions if its result
// depends on the server: on the syntax, the types, the locks or the names that it accepts.
// What finds errors in the logic of the app needs one version of each kind: many cases, a
// failure at each step, or a test that waits.
func Newest(servers []DBConfig) []DBConfig {
	newest := []DBConfig{}
	for i, server := range servers {
		if i == len(servers)-1 || kindOf(servers[i+1]) != kindOf(server) {
			newest = append(newest, server)
		}
	}
	return newest
}

func kindOf(server DBConfig) string { return strings.TrimRight(server.Name, "0123456789") }

// OnServers runs the test on all these servers at the same time. It cannot use t.Setenv, see Run.
func OnServers(t *testing.T, servers []DBConfig, test func(t *testing.T, server DBConfig)) {
	t.Helper()
	for _, server := range servers {
		t.Run(server.Name, func(t *testing.T) {
			t.Parallel()
			test(t, server)
		})
	}
}

// NewClient creates the client for a server of MysqlConfigs or PostgresConfigs.
func NewClient(t *testing.T, server DBConfig, sb *schema.Builder, migrationDir string) DBClient {
	t.Helper()
	if IsMySQLFamily(server.Name) {
		return NewMySQLClient(t, server, sb, migrationDir)
	}
	return NewPostgresClient(t, server, sb, migrationDir)
}

// Run is for the TestMain of tests that start apps: the config of the apps must not come from
// the environment. It returns the code for os.Exit.
func Run(m *testing.M) int {
	for _, name := range []string{
		"MAIL", "AUTH", "STORAGE", "APP_DIR", "DB_DRIVER", "DB_MIGRATION_MODE", "MCP_ENABLED", "SCHEMA_STORE", "SCHEMA_KEEP_VERSIONS",
	} {
		_ = os.Unsetenv(name)
	}
	defer dropAppDatabases()
	return m.Run()
}

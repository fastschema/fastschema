package entdbadapter

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var specialValues = []string{
	"plain", "", " with spaces ", `it's`, `"quoted"`, `back\slash`, `\'`, "a=b", "p@ss:w/ord?x=1&y#z%41", "tab\there", "mật khẩu",
}

func TestPostgresDSNKeepsValues(t *testing.T) {
	for _, value := range specialValues {
		config, err := pgx.ParseConfig(CreateDBDSN(&db.Config{
			Driver: "pgx", Host: "localhost", Port: "5432", User: "user", Name: "database" + value, Pass: value,
		}))
		require.NoError(t, err, "%q", value)
		assert.Equal(t, value, config.Password)
		assert.Equal(t, "database"+value, config.Database)
		assert.Equal(t, "user", config.User)
		assert.Nil(t, config.TLSConfig, "connections are not encrypted by default")
	}
}

func TestPostgresSSLMode(t *testing.T) {
	parse := func(mode string) (*pgx.ConnConfig, error) {
		return pgx.ParseConfig(CreateDBDSN(&db.Config{
			Driver: "pgx", Host: "db.example.com", Port: "5432", User: "user", Name: "database", SSLMode: mode,
		}))
	}

	for mode, expected := range map[string]struct{ encrypted, fallback, checksName bool }{
		"":            {},
		"disable":     {},
		"allow":       {fallback: true},
		"prefer":      {encrypted: true, fallback: true},
		"require":     {encrypted: true},
		"verify-ca":   {encrypted: true},
		"verify-full": {encrypted: true, checksName: true},
	} {
		config, err := parse(mode)
		require.NoError(t, err, mode)
		assert.Equal(t, expected.encrypted, config.TLSConfig != nil, mode)
		assert.Equal(t, expected.fallback, len(config.Fallbacks) > 0, mode)
		if expected.encrypted {
			assert.Equal(t, expected.checksName, !config.TLSConfig.InsecureSkipVerify, mode)
		}
		if mode == "verify-ca" {
			assert.NotNil(t, config.TLSConfig.VerifyPeerCertificate)
		}
	}

	_, err := NewClient(
		&db.Config{Driver: "pgx", Host: "localhost", Port: "1", SSLMode: "verify", MigrationMode: "manual"},
		utils.Must(schema.NewBuilderFromDir(t.TempDir())),
	)
	require.ErrorContains(t, err, "sslmode is invalid")
}

// Everyone can get a certificate of a public authority for a host of their own, so without
// a configured authority the name of the server has to be checked as well.
func TestPostgresVerifyCAWithoutAuthorityChecksName(t *testing.T) {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		t.Skip("the verifier of the system reports the unknown authority before the wrong name")
	}
	t.Setenv("PGSSLROOTCERT", "")
	t.Setenv("HOME", t.TempDir())

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		DNSNames:     []string{"other.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)

	config, err := pgx.ParseConfig(CreateDBDSN(&db.Config{
		Driver: "pgx", Host: "db.example.com", Port: "5432", User: "user", Name: "database", SSLMode: "verify-ca",
	}))
	require.NoError(t, err)

	var wrongName x509.HostnameError
	require.ErrorAs(t, config.TLSConfig.VerifyPeerCertificate([][]byte{certificate}, nil), &wrongName)
	assert.Equal(t, "db.example.com", wrongName.Host)
}

func TestMySQLDSN(t *testing.T) {
	for _, value := range specialValues {
		config, err := mysql.ParseDSN(CreateDBDSN(&db.Config{
			Driver: "mysql", Host: "localhost", Port: "3306", User: "user", Name: "database" + value,
		}))
		require.NoError(t, err, "%q", value)
		assert.Equal(t, "database"+value, config.DBName)
	}

	for mode, tls := range map[string]string{
		"": "", "disable": "", "allow": "preferred", "prefer": "preferred", "require": "skip-verify", "verify-full": "true",
	} {
		config, err := mysql.ParseDSN(CreateDBDSN(&db.Config{Driver: "mysql", Host: "::1", Port: "3306", SSLMode: mode}))
		require.NoError(t, err, mode)
		assert.Equal(t, tls, config.TLSConfig, mode)
		assert.Equal(t, "[::1]:3306", config.Addr)
	}

	// A mode that cannot be used must not silently become a weaker one.
	for _, mode := range []string{"verify-ca", "unknown"} {
		_, err := NewClient(
			&db.Config{Driver: "mysql", Host: "localhost", Port: "1", SSLMode: mode, MigrationMode: "manual"},
			utils.Must(schema.NewBuilderFromDir(t.TempDir())),
		)
		require.ErrorContains(t, err, mode)
	}
}

func TestSQLiteDSNKeepsPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "100%41 #1 it's.db")
	client, err := NewClient(
		&db.Config{Driver: "sqlite", Name: path, MigrationDir: t.TempDir()},
		utils.Must(schema.NewBuilderFromDir(t.TempDir())),
	)
	require.NoError(t, err)
	_, err = client.Exec(context.Background(), "CREATE TABLE t (id integer)")
	require.NoError(t, err)
	require.NoError(t, client.Close())
	_, err = os.Stat(path)
	require.NoError(t, err)
}

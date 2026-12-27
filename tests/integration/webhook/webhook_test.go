package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	toolservice "github.com/fastschema/fastschema/services/tool"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const noteSchema = `{"name": "note", "namespace": "notes", "label_field": "title", "fields": [
	{"type": "string", "name": "title", "label": "Title"},
	{"type": "text", "name": "body", "label": "Body", "optional": true}
]}`

type createClient func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient

func TestSQLite(t *testing.T) {
	testWebhooks(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
		return h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "webhook.db"), migrationDir, sb)
	})
}

func TestMySQL(t *testing.T) {
	for _, cfg := range h.MysqlConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testWebhooks(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewMySQLClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

func TestPostgres(t *testing.T) {
	for _, cfg := range h.PostgresConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testWebhooks(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewPostgresClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

type instance struct {
	*fastschema.App

	t       *testing.T
	log     *logger.MockLogger
	handler http.HandlerFunc
	token   string
}

func (i *instance) send(method, path string, body any) (int, map[string]any) {
	i.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(u.Must(json.Marshal(body))))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+i.token)
	resp := httptest.NewRecorder()
	i.handler(resp, req)
	result := struct{ Data map[string]any }{}
	_ = json.Unmarshal(resp.Body.Bytes(), &result)
	return resp.Code, result.Data
}

func (i *instance) create(client db.Client, title string) (any, error) {
	return u.Must(client.Model("note")).Create(context.Background(), entity.New().Set("title", title).Set("body", "text"))
}

// testWebhooks starts the app with a database of a version without webhooks.
func testWebhooks(t *testing.T, create createClient) {
	for _, name := range []string{"MAIL", "AUTH", "STORAGE", "APP_DIR", "DB_DRIVER", "DB_MIGRATION_MODE"} {
		t.Setenv(name, "")
	}
	oldSchemas := u.Filter(fs.SystemSchemaTypes, func(s any) bool {
		switch s.(type) {
		case fs.Webhook, fs.WebhookDelivery:
			return false
		}
		return true
	})
	require.Len(t, oldSchemas, len(fs.SystemSchemaTypes)-2)
	dir := t.TempDir()
	schemaDir, migrationDir := filepath.Join(dir, "data", "schemas"), filepath.Join(dir, "data", "migrations")
	require.NoError(t, u.MkDirs(schemaDir, migrationDir))
	require.NoError(t, u.WriteFile(filepath.Join(schemaDir, "note.json"), noteSchema))
	old := create(t, u.Must(schema.NewBuilderFromDir(schemaDir, oldSchemas...)), migrationDir).C
	require.NoError(t, toolservice.Setup(t.Context(), old, logger.CreateMockLogger(true), "admin", "admin@site.local", "password"))
	dbConfig := *old.Config()
	require.NoError(t, old.Close())

	start := func(mode string) *instance {
		config, log := dbConfig, logger.CreateMockLogger(true)
		config.MigrationMode, config.Hooks, config.Logger = mode, nil, log
		app, err := fastschema.New(&fs.Config{
			Dir: dir, HideResourcesInfo: true, Logger: log, DBConfig: &config, AppKey: strings.Repeat("k", 32),
			WebhookConfig:  &fs.WebhookConfig{Enabled: true},
			OutboundConfig: &fs.OutboundConfig{AllowedNetworks: []string{"127.0.0.1"}},
		})
		require.NoError(t, err)
		i := &instance{App: app, t: t, log: log, handler: u.Must(app.HTTPAdaptor())}
		status, data := i.send("POST", "/api/auth/local/login", map[string]any{"login": "admin", "password": "password"})
		require.Equal(t, 200, status)
		i.token = data["token"].(string)
		return i
	}

	var mu sync.Mutex
	received := map[string]int{}
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
		mu.Lock()
		defer mu.Unlock()
		received[req.Header.Get("webhook-id")]++
	}))
	defer target.Close()
	count := func() (ids, requests int) {
		mu.Lock()
		defer mu.Unlock()
		for _, n := range received {
			requests += n
		}
		return len(received), requests
	}

	// Without the migration, only the webhooks do not work.
	manual := start("manual")
	_, err := manual.create(manual.DB(), "before the migration")
	require.NoError(t, err)
	status, _ := manual.send("GET", "/api/webhook", nil)
	assert.Equal(t, 503, status)
	require.NoError(t, manual.Shutdown())
	warnings := u.Filter(manual.log.Messages, func(m *logger.MockLoggerMessage) bool { return strings.Contains(m.String(), "webhook:") })
	assert.NotEmpty(t, warnings)

	first, second := start("auto"), start("auto")
	defer func() {
		assert.NoError(t, first.Shutdown())
		assert.NoError(t, second.Shutdown())
	}()
	status, created := first.send("POST", "/api/webhook", map[string]any{
		"name": "Gr\u00f6\u00dfe", "url": target.URL, "schemas": []string{"note"},
		"events": []string{"content.create", "content.update", "content.delete"},
	})
	require.Equal(t, 200, status, "%v", created)
	second.Services().Webhook().Refresh(t.Context())

	// Requests store deliveries while two instances send others.
	const workers, perWorker = 6, 25
	errs := make(chan error, workers)
	for worker := range workers {
		go func() {
			i := []*instance{first, second}[worker%2]
			errs <- func() error {
				for n := range perWorker {
					title := fmt.Sprintf("%d-%d", worker, n)
					if n%5 == 0 {
						if err := db.WithTx(i.DB(), context.Background(), func(tx db.Client) error {
							_, err := i.create(tx, title)
							return err
						}); err != nil {
							return err
						}
					} else if _, err := i.create(i.DB(), title); err != nil {
						return err
					}
				}
				return nil
			}()
		}()
	}
	for range workers {
		require.NoError(t, <-errs)
	}

	notes := u.Must(first.DB().Model("note"))
	const total = workers * perWorker
	affected, err := notes.Mutation().Where(db.NEQ("title", "before the migration")).Update(t.Context(), entity.New().Set("body", "new"))
	require.NoError(t, err)
	assert.Equal(t, total, affected)
	_, err = notes.Mutation().Where(db.NEQ("title", "before the migration")).Delete(t.Context())
	require.NoError(t, err)

	assert.Eventually(t, func() bool { ids, _ := count(); return ids == 3*total }, 30*time.Second, 50*time.Millisecond)
	ids, requests := count()
	assert.Equal(t, 3*total, ids)
	assert.Equal(t, ids, requests, "nothing is sent twice")

	assert.Eventually(t, func() bool {
		_, list := second.send("GET", "/api/webhook/delivery?status=success&limit=5&page=2", nil)
		items, _ := list["items"].([]any)
		return list["total"] == float64(3*total) && len(items) == 5
	}, 30*time.Second, 50*time.Millisecond)
	updates, err := db.Builder[*fs.WebhookDelivery](first.DB()).Where(db.EQ("event", "content.update")).Limit(1).Get(t.Context())
	require.NoError(t, err)
	require.Len(t, updates, 1)
	assert.Contains(t, updates[0].Payload, `"changed":["body"]`)
	assert.Contains(t, updates[0].Payload, `"body":"new"`)

	// A rollback leaves nothing, also in a savepoint of MySQL and PostgreSQL.
	require.Error(t, db.WithTx(first.DB(), t.Context(), func(tx db.Client) error {
		_, err := first.create(tx, "rolled back")
		require.NoError(t, err)
		return assert.AnError
	}))
	stored, err := db.Builder[*fs.WebhookDelivery](first.DB()).Count(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 3*total, stored)

	id := created["id"].(string)
	status, rotated := second.send("POST", "/api/webhook/"+id+"/rotate", nil)
	require.Equal(t, 200, status)
	assert.NotEqual(t, created["secret"], rotated["secret"])
	status, test := second.send("POST", "/api/webhook/"+id+"/test", nil)
	require.Equal(t, 200, status)
	assert.Equal(t, "success", test["status"])
	status, _ = second.send("DELETE", "/api/webhook/"+id, nil)
	require.Equal(t, 200, status)
	stored, err = db.Builder[*fs.WebhookDelivery](first.DB()).Count(t.Context())
	require.NoError(t, err)
	assert.Zero(t, stored)

	for _, i := range []*instance{first, second} {
		for _, message := range i.log.Messages {
			assert.False(t, strings.Contains(message.String(), "webhook:"), message.String())
		}
	}
}

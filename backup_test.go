package fastschema_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const backupPassphrase = "a long secret passphrase"

func newBackupApp(t *testing.T, change ...func(config *fs.Config)) *webhookApp {
	t.Helper()
	a := newWebhookApp(t, append([]func(config *fs.Config){func(config *fs.Config) {
		config.BackupConfig = &fs.BackupConfig{Enabled: true}
	}}, change...)...)
	return a.start()
}

func backupBody() map[string]any { return map[string]any{"passphrase": backupPassphrase} }

func (a *webhookApp) backupDir() string { return a.Config().BackupConfig.Dir }

func (a *webhookApp) backupFiles() []string {
	a.t.Helper()
	files, err := filepath.Glob(filepath.Join(a.backupDir(), "*"))
	require.NoError(a.t, err)
	return utils.Map(files, filepath.Base)
}

// makeBackup waits until the backup has ended.
func (a *webhookApp) makeBackup() webhookResponse {
	a.t.Helper()
	return a.waitBackup(a.ok("POST", "/api/backup", backupBody()).text("id"))
}

func (a *webhookApp) waitBackup(id string) webhookResponse {
	a.t.Helper()
	var resp webhookResponse
	require.Eventually(a.t, func() bool {
		resp = a.ok("GET", "/api/backup/"+id, nil)
		return resp.text("state") != "running"
	}, patience, 20*time.Millisecond)
	return resp
}

func TestBackupRoutes(t *testing.T) {
	a := newBackupApp(t)
	a.createArticle("first")
	list := a.ok("GET", "/api/backup", nil)
	assert.EqualValues(t, 5, list.get("keep"))
	assert.Empty(t, list.get("items"))
	assert.NotNil(t, list.get("items"))

	started := a.ok("POST", "/api/backup", backupBody())
	assert.Equal(t, "running", started.text("state"))
	assert.Equal(t, "admin", started.text("created_by"))
	assert.Nil(t, started.get("not_included"))
	assert.Equal(t, "no-store", started.header.Get("Cache-Control"))

	id := started.text("id")
	done := a.waitBackup(id)
	require.Equal(t, "success", done.text("state"), done.body)
	assert.Equal(t, done.get("tables"), done.get("tables_total"))
	assert.Positive(t, done.get("rows"))
	assert.NotEmpty(t, done.text("finished_at"))
	assert.Contains(t, done.body, "everybody has to sign in again")

	download := a.send("GET", "/api/backup/"+id+"/download", a.root, nil)
	require.Equal(t, 200, download.status)
	assert.Equal(t, "no-store", download.header.Get("Cache-Control"))
	assert.Equal(t, `attachment; filename="`+done.text("file")+`"`, download.header.Get("Content-Disposition"))
	assert.EqualValues(t, len(download.body), done.get("size"))
	assert.Regexp(t, `^age-encryption.org/v1\n-> scrypt \S+ 17\n`, download.body, "the tests of other packages use a weaker key")
	info, manifest, err := backup.Verify(strings.NewReader(download.body), backupPassphrase)
	require.NoError(t, err)
	assert.Contains(t, info.Schemas, "article")
	assert.False(t, info.UploadedFiles)
	for i, table := range info.Tables {
		if table.Name == "articles" {
			assert.EqualValues(t, 1, manifest.Tables[i].Rows)
		}
		assert.NotContains(t, []string{"sessions", "_backups", "_schema_versions", "_webhook_deliveries"}, table.Name)
	}

	assert.Equal(t, "true", strings.TrimSpace(string(mustJSON(a.ok("DELETE", "/api/backup/"+id, nil).data))))
	assert.Empty(t, a.backupFiles())
	assert.Equal(t, 404, a.send("GET", "/api/backup/"+id, a.root, nil).status)
	assert.Equal(t, 404, a.send("GET", "/api/backup/"+id+"/download", a.root, nil).status)
	assert.Equal(t, 404, a.send("DELETE", "/api/backup/"+id, a.root, nil).status)

	actions := []string{}
	activities, err := db.Builder[*fs.Activity](a.DB()).Where(db.EQ("schema_name", fs.BackupSchema)).Order("created_at").Get(t.Context())
	require.NoError(t, err)
	for _, activity := range activities {
		actions = append(actions, activity.Action)
		assert.Equal(t, id, activity.RecordID)
		assert.NotNil(t, activity.ActorID)
	}
	assert.Equal(t, []string{"create", "download", "delete"}, actions)
	assert.Equal(t, true, a.ok("GET", "/api/config", nil).get("backups"))
	assert.NotContains(t, string(mustJSON(a.ResourcesList())), "backup")
}

func mustJSON(value any) []byte { return utils.Must(json.Marshal(value)) }

func jsonObject(t *testing.T, text string) map[string]any {
	t.Helper()
	object := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(text), &object))
	return object
}

// The passphrase is in no log, record or answer.
func TestBackupPassphraseIsSecret(t *testing.T) {
	a := newBackupApp(t)
	a.makeBackup()
	for _, body := range []string{
		`{"passphrase": "` + backupPassphrase + `"`, `{"passphrase": ["` + backupPassphrase + `"]}`, `"` + backupPassphrase + `"`,
		`{"passphrase": "` + backupPassphrase + `", "a": }`, backupPassphrase, `{"passphrase": "secret pass"}`, ``, `{}`, `null`,
	} {
		req := httptest.NewRequest("POST", "/api/backup", bytes.NewReader([]byte(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+a.root)
		resp := a.do(req)
		assert.GreaterOrEqual(t, resp.status, 400, body)
		assert.Less(t, resp.status, 500, "%s: %s", body, resp.body)
		assert.NotContains(t, resp.body, "secret pass")
	}
	assert.Equal(t, 422, a.send("POST", "/api/backup?passphrase=secret+pass&Passphrase2=secret+pass", a.root, map[string]any{}).status)
	for _, message := range a.log.All() {
		assert.NotContains(t, message.String(), "secret pass")
	}
	rows := string(mustJSON(utils.Must(db.Builder[*fs.Activity](a.DB()).Get(t.Context()))))
	rows += string(mustJSON(utils.Must(db.Builder[*fs.Backup](a.DB()).Get(t.Context()))))
	assert.NotContains(t, rows, "secret pass")
}

func TestBackupRights(t *testing.T) {
	a := newBackupApp(t)
	id := a.makeBackup().text("id")
	ctx := context.Background()
	role, err := db.Builder[*fs.Role](a.DB()).Where(db.EQ("name", "editor")).First(ctx)
	require.NoError(t, err)
	for _, resource := range []string{"api.backup.*", "api.backup.list", "api.backup.download", "api.backup.create", "api.content._backup.list"} {
		_, err := db.Create[*fs.Permission](ctx, a.DB(), entity.New().Set("role_id", role.ID).Set("resource", resource).Set("value", "allow"))
		require.NoError(t, err)
	}
	require.NoError(t, a.UpdateCache(ctx))
	key := a.ok("POST", "/api/api-key", map[string]any{"name": "key", "role_ids": []any{role.ID.String()}}).text("key")
	require.NotEmpty(t, key)

	for name, token := range map[string]string{"guest": "", "user": a.user, "api key": key} {
		want := map[bool]int{true: 401, false: 403}[token == ""]
		for _, request := range [][2]string{
			{"GET", "/api/backup"}, {"POST", "/api/backup"}, {"GET", "/api/backup/" + id}, {"GET", "/api/backup/" + id + "/download"},
			{"DELETE", "/api/backup/" + id},
		} {
			var body any
			if request[0] == "POST" {
				body = backupBody()
			}
			resp := a.send(request[0], request[1], token, body)
			assert.Contains(t, []int{want, 403}, resp.status, "%s %s %s: %s", name, request[0], request[1], resp.body)
			assert.NotContains(t, resp.body, "backup-")
		}
	}
	assert.Nil(t, a.send("GET", "/api/config", a.user, nil).get("backups"))
	for _, path := range []string{"/api/content/_backup", "/api/content/_backup/" + id, "/api/schema/_backup"} {
		assert.GreaterOrEqual(t, a.send("GET", path, a.root, nil).status, 400, path)
	}
	assert.NotContains(t, a.ok("GET", "/api/config", nil).body, `"_backup"`)
	assert.Len(t, a.backupFiles(), 1)

	// An API key is refused even if its role becomes root.
	_, err = a.DB().DB().Exec("UPDATE roles SET root = true WHERE name = 'editor'")
	require.NoError(t, err)
	require.NoError(t, a.UpdateCache(ctx))
	assert.Equal(t, 200, a.send("GET", "/api/backup", a.user, nil).status)
	assert.Equal(t, 403, a.send("GET", "/api/backup/"+id+"/download", key, nil).status)

	// The role is checked at each request, not only when the backup starts.
	_, err = db.Update[*fs.User](ctx, a.DB(), entity.New().Set("$clear", entity.New().Set("roles", []*entity.Entity{entity.New(rootRoleID(t, a))})),
		[]*db.Predicate{db.EQ("username", "admin")})
	require.NoError(t, err)
	assert.Equal(t, 403, a.send("GET", "/api/backup/"+id+"/download", a.root, nil).status)
}

func rootRoleID(t *testing.T, a *webhookApp) string {
	t.Helper()
	role, err := db.Builder[*fs.Role](a.DB()).Where(db.EQ("root", true)).First(t.Context())
	require.NoError(t, err)
	return role.ID.String()
}

func TestBackupsAreOffByDefault(t *testing.T) {
	a := newWebhookApp(t).start()
	assert.Equal(t, 404, a.send("GET", "/api/backup", a.root, nil).status)
	assert.Equal(t, 404, a.send("POST", "/api/backup", a.root, backupBody()).status)
	assert.Nil(t, a.ok("GET", "/api/config", nil).get("backups"))
	var tables int
	require.NoError(t, a.DB().DB().QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE name LIKE '%backup%' OR name LIKE '%restore%'").Scan(&tables))
	assert.Zero(t, tables)
	assert.NoDirExists(t, filepath.Join(a.Dir(), "data", "backups"))
}

func (a *webhookApp) insertBackup(id, file, state, slot string, leaseUntil int64) {
	a.t.Helper()
	_, err := a.DB().DB().Exec("INSERT INTO _backups (id, file, state, slot, lease_until, error, created_by, started_at, finished_at, size, records, "+
		"tables, tables_total, not_included, problems) VALUES (?, ?, ?, ?, ?, '', 'admin', 1, 0, 0, 0, 0, 0, '', '')", id, file, state, slot, leaseUntil)
	require.NoError(a.t, err)
}

const (
	otherBackup     = "0191d0f0-0000-7000-8000-000000000001"
	otherBackupFile = "backup-20260101-000000-800000000001.tar.gz.age"
)

func TestBackupRunsOnce(t *testing.T) {
	a := newBackupApp(t)
	a.insertBackup(otherBackup, otherBackupFile, "running", "running", time.Now().Add(time.Minute).UnixMilli())
	resp := a.send("POST", "/api/backup", a.root, backupBody())
	assert.Equal(t, 409, resp.status, resp.body)
	assert.Equal(t, 409, a.send("DELETE", "/api/backup/"+otherBackup, a.root, nil).status)
	assert.Equal(t, 409, a.send("GET", "/api/backup/"+otherBackup+"/download", a.root, nil).status)

	for _, request := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/schema", jsonObject(t, strings.ReplaceAll(articleSchema, "article", "page"))},
		{"PUT", "/api/schema/article", map[string]any{"schema": jsonObject(t, articleSchema)}},
		{"DELETE", "/api/schema/article", nil},
	} {
		resp := a.send(request.method, request.path, a.root, request.body)
		assert.Equal(t, 409, resp.status, "%s: %s", request.method, resp.body)
		assert.Contains(t, resp.body, "A backup is running")
	}
	a.createArticle("Content can be written")
}

// An instance that was killed leaves a row and a file.
func TestBackupThatWasInterrupted(t *testing.T) {
	a := newBackupApp(t)
	partial, other := filepath.Join(a.backupDir(), otherBackupFile+".partial"), filepath.Join(a.backupDir(), "notes.txt")
	require.NoError(t, os.WriteFile(partial, []byte("x"), 0600))
	require.NoError(t, os.WriteFile(other, []byte("x"), 0600))
	a.insertBackup(otherBackup, otherBackupFile, "running", "running", time.Now().Add(-time.Second).UnixMilli())
	item := a.ok("GET", "/api/backup", nil)
	assert.Equal(t, "failed", item.text("items", 0, "state"))
	assert.Contains(t, item.text("items", 0, "error"), "was stopped during the backup")
	assert.Equal(t, []string{"notes.txt"}, a.backupFiles())
	require.Equal(t, "success", a.makeBackup().text("state"))
}

func TestBackupsAreLimited(t *testing.T) {
	a := newBackupApp(t, func(config *fs.Config) { config.BackupConfig.Keep = 2 })
	ids := []string{}
	for range 3 {
		ids = append(ids, a.makeBackup().text("id"))
	}
	require.Eventually(t, func() bool { return len(a.backupFiles()) == 2 }, patience, 20*time.Millisecond)
	require.Eventually(t, func() bool { return a.send("GET", "/api/backup/"+ids[0], a.root, nil).status == 404 }, patience, 20*time.Millisecond)

	// A backup that fails removes no older one.
	_, err := a.DB().DB().Exec("ALTER TABLE articles RENAME COLUMN body TO other")
	require.NoError(t, err)
	failed := a.makeBackup()
	assert.Equal(t, "failed", failed.text("state"))
	assert.Contains(t, failed.text("error"), "the column body of the table articles does not exist")
	assert.Len(t, a.backupFiles(), 2)
	assert.Equal(t, "success", a.ok("GET", "/api/backup/"+ids[1], nil).text("state"))
}

// The name of the file is from the database, which others can change.
func TestBackupWithAnotherFileName(t *testing.T) {
	a := newBackupApp(t)
	secret := filepath.Join(a.backupDir(), "..", "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("secret"), 0600))
	for i, name := range []string{"../secret.txt", "..\\secret.txt", secret, "", "notes.txt", otherBackupFile + "/../../secret.txt"} {
		id := strings.Replace(otherBackup, "01", string(rune('a'+i))+"1", 1)
		a.insertBackup(id, name, "success", id, 0)
		assert.Equal(t, 500, a.send("GET", "/api/backup/"+id+"/download", a.root, nil).status, name)
		assert.Equal(t, 200, a.send("DELETE", "/api/backup/"+id, a.root, nil).status, name)
	}
	assert.FileExists(t, secret)

	a.insertBackup(otherBackup, otherBackupFile, "success", otherBackup, 0)
	assert.Equal(t, 404, a.send("GET", "/api/backup/"+otherBackup+"/download", a.root, nil).status, "a file of another instance")
}

// A backup whose result cannot be stored is no backup.
func TestBackupWithoutResult(t *testing.T) {
	a := newBackupApp(t)
	_, err := a.DB().DB().Exec("CREATE TRIGGER refuse BEFORE UPDATE ON _backups WHEN NEW.state = 'success' BEGIN SELECT RAISE(ABORT, 'refused'); END")
	require.NoError(t, err)
	failed := a.makeBackup()
	assert.Equal(t, "failed", failed.text("state"))
	assert.Contains(t, failed.text("error"), "its result could not be stored")
	assert.Empty(t, a.backupFiles())
}

func TestShutdownDuringBackup(t *testing.T) {
	a := newBackupApp(t)
	for range 50 {
		a.createArticle(strings.Repeat("a", 200))
	}
	id := a.ok("POST", "/api/backup", backupBody()).text("id")
	dir, config := a.backupDir(), a.Config()
	require.NoError(t, a.Shutdown())
	files, err := filepath.Glob(filepath.Join(dir, "*.partial"))
	require.NoError(t, err)
	assert.Empty(t, files)

	again, err := fastschema.New(&fs.Config{Dir: config.Dir, AppKey: config.AppKey, Logger: a.log, HideResourcesInfo: true, BackupConfig: &fs.BackupConfig{Enabled: true}})
	require.NoError(t, err)
	shutdownAfter(t, again)
	row, err := db.Builder[*fs.Backup](again.DB()).Where(db.EQ("id", id)).First(t.Context())
	require.NoError(t, err)
	assert.Contains(t, []string{"failed", "success"}, row.State)
	assert.Equal(t, id, row.Slot)
}

// A download that has begun can end if somebody deletes the backup, or the file stays.
func TestDeleteDuringDownload(t *testing.T) {
	a := newBackupApp(t)
	done := a.makeBackup()
	path := "/api/backup/" + done.text("id")
	req := httptest.NewRequest(http.MethodGet, path+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+a.root)
	resp, err := a.server.Test(req, 30_000)
	require.NoError(t, err)
	first := make([]byte, 10)
	_, err = io.ReadFull(resp.Body, first)
	require.NoError(t, err)
	assert.Contains(t, []int{200, 409}, a.send("DELETE", path, a.root, nil).status)
	rest, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	_, _, err = backup.Verify(bytes.NewReader(append(first, rest...)), backupPassphrase)
	require.NoError(t, err)
}

func TestBackupDirectory(t *testing.T) {
	for name, tt := range map[string]struct{ dir, want string }{
		"in the public disk":   {"data/public/backups", "overlap"},
		"the public disk":      {"data/public", "overlap"},
		"around the disk":      {"data", "overlap"},
		"around with dots":     {"data/public/../../data", "overlap"},
		"beside the disk":      {"data/public-backups", ""},
		"through another path": {"data/schemas/../public/x", "overlap"},
	} {
		t.Run(name, func(t *testing.T) {
			clearEnvs(t)
			t.Setenv("BACKUP_ENABLED", "true")
			t.Setenv("BACKUP_DIR", tt.dir)
			dir := tempDir(t)
			app, err := fastschema.New(&fs.Config{Dir: dir, HideResourcesInfo: true})
			if tt.want != "" {
				require.ErrorContains(t, err, tt.want)
				return
			}
			require.NoError(t, err)
			shutdownAfter(t, app)
			assert.DirExists(t, filepath.Join(dir, tt.dir))
		})
	}

	t.Run("links", func(t *testing.T) {
		clearEnvs(t)
		dir, outside := tempDir(t), tempDir(t)
		inside := filepath.Join(dir, "data", "public", "inside")
		require.NoError(t, os.MkdirAll(filepath.Join(inside, "deeper"), 0755))
		link, away := filepath.Join(dir, "data", "public", "link"), filepath.Join(tempDir(t), "away")
		linkDir(t, outside, link)
		linkDir(t, inside, away)
		for _, path := range []string{outside, filepath.Join(outside, "deeper"), link, away, filepath.Join(away, "deeper")} {
			_, err := fastschema.New(&fs.Config{Dir: dir, HideResourcesInfo: true, BackupConfig: &fs.BackupConfig{Enabled: true, Dir: path}})
			assert.ErrorContains(t, err, "overlap", path)
		}
	})

	for _, value := range []string{"0", "-1", "x"} {
		clearEnvs(t)
		t.Setenv("BACKUP_KEEP", value)
		_, err := fastschema.New(&fs.Config{Dir: tempDir(t), HideResourcesInfo: true})
		require.ErrorContains(t, err, "BACKUP_KEEP must be a number of at least 1")
	}
}

// linkDir creates a symbolic link, or a junction on Windows, which needs no special right.
func linkDir(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		require.NoError(t, os.Symlink(target, link))
		return
	}
	out, err := exec.CommandContext(t.Context(), "cmd", "/c", "mklink", "/J", filepath.FromSlash(link), filepath.FromSlash(target)).CombinedOutput()
	require.NoError(t, err, string(out))
}

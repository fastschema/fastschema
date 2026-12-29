package fastschema_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/require"
)

const (
	versionedSchema = `{"name": "post", "namespace": "posts", "label_field": "title", "versions": {"exclude": ["note"]}, "fields": [
		{"type": "string", "name": "title", "label": "Title"},
		{"type": "text", "name": "body", "label": "Body", "optional": true},
		{"type": "int", "name": "views", "label": "Views", "optional": true, "validation": {"min": 0}},
		{"type": "string", "name": "note", "label": "Note", "optional": true},
		{"type": "string", "name": "api_token", "label": "Token", "optional": true},
		{"type": "string", "name": "hidden", "label": "Hidden", "optional": true, "getter": "$undefined"},
		{"type": "relation", "name": "main", "label": "Main", "optional": true,
			"relation": {"schema": "tag", "field": "main_posts", "type": "o2m", "owner": false, "optional": true}},
		{"type": "relation", "name": "tags", "label": "Tags", "optional": true,
			"relation": {"schema": "tag", "field": "posts", "type": "m2m", "owner": false, "optional": true}}
	]}`
	taggedSchema = `{"name": "tag", "namespace": "tags", "label_field": "name", "fields": [
		{"type": "string", "name": "name", "label": "Name"},
		{"type": "relation", "name": "main_posts", "label": "Main posts", "optional": true,
			"relation": {"schema": "post", "field": "main", "type": "o2m", "owner": true, "optional": true}},
		{"type": "relation", "name": "posts", "label": "Posts", "optional": true,
			"relation": {"schema": "post", "field": "tags", "type": "m2m", "owner": true, "optional": true}}
	]}`
)

// versionsApp has the schema post with versions, tag without, and the ones of webhookApp.
type versionsApp struct {
	*webhookApp
}

func newVersionsApp(t *testing.T, change ...func(config *fs.Config)) *versionsApp {
	t.Helper()
	files := func(config *fs.Config) {
		require.NoError(t, utils.WriteFile(config.Dir+"/data/schemas/post.json", versionedSchema))
		require.NoError(t, utils.WriteFile(config.Dir+"/data/schemas/tag.json", taggedSchema))
	}
	return &versionsApp{newWebhookApp(t, append([]func(*fs.Config){files}, change...)...)}
}

func (a *versionsApp) create(path string, data map[string]any) string {
	a.t.Helper()
	return a.ok("POST", "/api/content/"+path, data).text("id")
}

// stored are the versions of a record from the oldest to the newest.
func (a *versionsApp) stored(id string) []*fs.ContentVersion {
	a.t.Helper()
	versions, err := db.Builder[*fs.ContentVersion](a.DB()).Where(db.EQ("record_id", id)).Get(a.t.Context())
	require.NoError(a.t, err)
	slices.SortFunc(versions, func(x, y *fs.ContentVersion) int { return int(x.Number - y.Number) })
	return versions
}

func (a *versionsApp) steps(id string) string {
	a.t.Helper()
	steps := utils.Map(a.stored(id), func(v *fs.ContentVersion) string { return fmt.Sprintf("%d %s", v.Number, v.Action) })
	return strings.Join(steps, ", ")
}

func versionData(t *testing.T, version *fs.ContentVersion) map[string]any {
	t.Helper()
	data := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(version.Data), &data))
	return data
}

// role creates a user with one role and returns the token.
func (a *versionsApp) role(name string, permissions map[string]string) string {
	a.t.Helper()
	ctx := a.t.Context()
	role, err := db.Create[*fs.Role](ctx, a.DB(), entity.New().Set("name", name))
	require.NoError(a.t, err)
	for resource, value := range permissions {
		_, err := db.Create[*fs.Permission](ctx, a.DB(), entity.New().Set("role_id", role.ID).Set("resource", resource).Set("value", value))
		require.NoError(a.t, err)
	}
	_, err = db.Create[*fs.User](ctx, a.DB(), entity.New().Set("username", name).Set("provider", "local").
		Set("password", "user-password").Set("active", true).Set("roles", []*entity.Entity{entity.New(role.ID)}))
	require.NoError(a.t, err)
	require.NoError(a.t, a.UpdateCache(ctx))
	return a.login(name, "user-password")
}

func (a *versionsApp) sendIfMatch(path, match string, body any) webhookResponse {
	a.t.Helper()
	req := httptest.NewRequest("PUT", path, strings.NewReader(string(utils.Must(json.Marshal(body)))))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.root)
	req.Header.Set("If-Match", match)
	return a.do(req)
}

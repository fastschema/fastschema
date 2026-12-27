package fastschema_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The answer must be what an upload does, for the rule of each role.
func TestDisksForUploads(t *testing.T) {
	storage := strings.Replace(privateStorage, `"disks": [`, `"disks": [
		{"name": "invoices", "driver": "local", "root": "./invoices", "private": true},`, 1)
	defaultIsPrivate := strings.Replace(storage, `"default_disk": "public"`, `"default_disk": "documents"`, 1)

	for _, tt := range []struct{ name, storage, rule, want string }{
		{"all", storage, "allow",
			`{"private":["invoices","documents"],"default_private":false,"default_allowed":true}`},
		{"one private disk", storage, `$context.Arg("disk") == "documents"`,
			`{"private":["documents"],"default_private":false,"default_allowed":false}`},
		{"only the default disk", storage, `$context.Arg("disk") == ""`,
			`{"private":[],"default_private":false,"default_allowed":true}`},
		{"the rule selects the disk", storage, `let _ = $context.SetArg("disk", "documents"); true`,
			`{"private":["documents"],"default_private":true,"default_allowed":true}`},
		{"the rule selects no disk that exists", storage, `let _ = $context.SetArg("disk", "missing"); true`, ""},
		{"nothing", storage, `$context.Arg("disk") == "missing"`, ""},
		{"private default disk", defaultIsPrivate, "allow",
			`{"private":["invoices","documents"],"default_private":true,"default_allowed":true}`},
		{"not the private default disk", defaultIsPrivate, `$context.Arg("disk") == "invoices"`,
			`{"private":["invoices"],"default_private":false,"default_allowed":false}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := newPrivateFilesApp(t, tt.storage)
			a.allow(a.reader, "api.file.upload", tt.rule)
			require.NoError(t, a.UpdateCache(context.Background()))
			key, _ := a.createKey(a.reader)

			// The parameters of this request say nothing about an upload.
			for _, query := range []string{"", "?disk=documents", "?disk=public"} {
				resp := a.send(http.MethodGet, "/api/file/disks"+query, key, nil)
				if tt.want == "" {
					assert.Equal(t, 403, resp.status, resp.body)
					continue
				}
				require.Equal(t, 200, resp.status, resp.body)
				assert.JSONEq(t, `{"data":`+tt.want+`}`, resp.body)
			}

			var disks struct {
				Private        []string `json:"private"`
				DefaultPrivate bool     `json:"default_private"`
				DefaultAllowed bool     `json:"default_allowed"`
			}
			if tt.want != "" {
				require.NoError(t, json.Unmarshal([]byte(tt.want), &disks))
			}
			for _, name := range []string{"documents", "invoices"} {
				resp := a.uploadContent("?disk="+name, key, "a.txt", "a", nil)
				stored := resp.status == 200 && resp.text("success", 0, "disk") == name
				assert.Equal(t, slices.Contains(disks.Private, name), stored, "%s: %s", name, resp.body)
			}
			resp := a.uploadContent("", key, "a.txt", "a", nil)
			assert.Equal(t, disks.DefaultAllowed, resp.status == 200, resp.body)
			assert.Equal(t, disks.DefaultPrivate, strings.Contains(resp.body, "signature="), resp.body)
		})
	}
}

// Code that runs after the route, such as a hook, sees the parameters of the request.
func TestDisksKeepsTheParameters(t *testing.T) {
	var args map[string]string
	a := newPrivateFilesApp(t, privateStorage, func(app *fastschema.App) {
		app.OnPostResolve(func(c fs.Context) error {
			if c.Resource().ID() == "api.file.disks" {
				args = maps.Clone(c.Args())
			}
			return nil
		})
	})
	a.allow(a.reader, "api.file.upload", `let a = $context.SetArg("disk", "documents"); let b = $context.SetArg("other", "x"); true`)
	require.NoError(t, a.UpdateCache(context.Background()))
	key, _ := a.createKey(a.reader)
	for query, want := range map[string]map[string]string{
		"": {}, "?disk=public&page=2": {"disk": "public", "page": "2"},
	} {
		require.Equal(t, 200, a.send(http.MethodGet, "/api/file/disks"+query, key, nil).status)
		assert.Equal(t, want, args)
	}
}

package api_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Managing roles can be delegated, but rules are code that runs with the database.
func TestOnlyRootChangesRules(t *testing.T) {
	type object = map[string]any
	const roleRule, permissionRule = `$context.User().Active`, `$context.Arg("id") != ""`

	app := CreateTestApp(t)
	manager := []*fs.Permission{{Resource: "api.role.*", Value: fs.PermissionTypeAllow.String()}}
	app.authService.Roles = func() []*fs.Role {
		return []*fs.Role{
			{ID: app.adminRoleID, Name: fs.RoleAdmin.Name, Root: true},
			{ID: app.userRoleID, Name: fs.RoleUser.Name, Permissions: manager},
		}
	}

	ctx := t.Context()
	createRole := func(name, rule, permission string) string {
		id := utils.Must(utils.Must(app.db.Model("role")).Create(ctx, entity.New().Set("name", name).Set("rule", rule)))
		utils.Must(utils.Must(app.db.Model("permission")).Create(ctx, entity.New().
			Set("resource", "a").Set("value", permission).Set("role_id", id)))
		return fmt.Sprintf("/api/role/%v", id.(uuid.UUID))
	}
	withRules := createRole("with rules", roleRule, permissionRule)
	plain := createRole("plain", "", "allow")
	withRule := utils.Must(db.Builder[*fs.Permission](app.db).Where(db.EQ("value", permissionRule)).First(ctx))
	moved := object{"permissions": []object{{"id": withRule.ID}}}

	state := func() string {
		return string(utils.Must(json.Marshal([]any{
			utils.Must(db.Builder[*fs.Role](app.db).Select("id", "name", "rule").Order("id").Get(ctx)),
			utils.Must(db.Builder[*fs.Permission](app.db).Select("id", "resource", "value", "role_id").Order("id").Get(ctx)),
		})))
	}
	permissions := func(value any) []object { return []object{{"resource": "a", "value": value}} }

	for _, tt := range []struct {
		name, path string // The path is empty for a new role.
		body       object
	}{
		{"create with a rule", "", object{"name": "new", "rule": "true"}},
		{"create with a rule in $set", "", object{"name": "new", "$set": object{"rule": "true"}}},
		{"create with a rule of a permission", "", object{"name": "new", "permissions": permissions("true")}},
		{"add a rule", plain, object{"rule": "true"}},
		{"add a rule in $set", plain, object{"$set": object{"rule": "true"}}},
		{"hide a rule behind an unchanged one", plain, object{"rule": "", "$set": object{"rule": "true"}}},
		{"change a rule", withRules, object{"rule": "true"}},
		{"remove a rule", withRules, object{"rule": ""}},
		{"remove a rule with null", withRules, object{"rule": nil}},
		{"remove a rule in $set", withRules, object{"$set": object{"rule": nil}}},
		{"remove a rule in $clear", withRules, object{"$clear": object{"rule": true}}},
		{"add a rule of a permission", plain, object{"permissions": permissions("true")}},
		{"add a permission with a rule", plain, object{"permissions": []object{
			{"resource": "a", "value": "allow"}, {"resource": "b", "value": "true"},
		}}},
		{"change a rule of a permission", withRules, object{"permissions": permissions("true")}},
		{"replace a rule of a permission", withRules, object{"permissions": permissions("allow")}},
		{"copy a rule to another permission", withRules, object{"permissions": []object{
			{"resource": "b", "value": permissionRule},
		}}},
		{"move a permission in $add", plain, object{"$add": moved}},
		{"move a permission in $set", plain, object{"$set": moved}},
		{"remove a permission in $clear", withRules, object{"$clear": moved}},
		{"create with the permission of another role", "", object{"name": "new", "$add": moved}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before := state()
			send := app.Put
			if tt.path == "" {
				tt.path, send = "/api/role", app.Post
			}
			resp, _ := send(tt.path, tt.body, app.normalToken)
			assert.Equal(t, 403, resp.Code, resp.Body.String())
			assert.JSONEq(t, before, state())
		})
	}

	for _, tt := range []struct {
		name, path, token string
		body              object
	}{
		{"create", "", app.normalToken, object{"name": "new 1", "rule": "", "permissions": permissions("allow")}},
		{"create without a value", "", app.normalToken, object{"name": "new 2", "permissions": []object{{"resource": "a"}}}},
		{"other fields", withRules, app.normalToken, object{"description": "changed"}},
		{"unchanged rules", withRules, app.normalToken, object{
			"description": "again", "rule": roleRule, "permissions": permissions(permissionRule),
		}},
		{"unchanged empty rule", plain, app.normalToken, object{"rule": "", "permissions": permissions("deny")}},
		{"add a permission", withRules, app.normalToken, object{"permissions": []object{
			{"resource": "a", "value": permissionRule}, {"resource": "b", "value": "deny"},
		}}},
		{"remove a permission", withRules, app.normalToken, object{"permissions": []object{{"resource": "b", "value": "deny"}}}},
		{"root creates", "", app.adminToken, object{"name": "new 3", "rule": "true", "permissions": permissions("true")}},
		{"root changes", withRules, app.adminToken, object{"rule": "true", "permissions": permissions("true")}},
		{"root removes", withRules, app.adminToken, object{"rule": "", "permissions": permissions("allow")}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			send := app.Put
			if tt.path == "" {
				tt.path, send = "/api/role", app.Post
			}
			resp, _ := send(tt.path, tt.body, tt.token)
			require.Equal(t, 200, resp.Code, resp.Body.String())
		})
	}
}

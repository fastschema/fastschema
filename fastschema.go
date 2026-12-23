package fastschema

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"sync"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/openapi"
	rs "github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/schema"
	"github.com/fastschema/fastschema/services"
	"github.com/fatih/color"
)

var (
	_       fs.App = (*App)(nil)
	Version string = "0.0.0"
)

type App struct {
	mu            sync.Mutex
	rolesMu       sync.RWMutex // protects roles
	updateCacheMu sync.Mutex   // held while the roles are loaded
	config        *fs.Config
	wd            string
	dir           string
	envFile       string
	dataDir       string
	logDir        string
	publicDir     string
	schemasDir    string
	migrationDir  string
	pluginsDir    string
	schemaBuilder *schema.Builder
	restResolver  *rs.RestfulResolver
	resources     *fs.ResourcesManager
	api           *fs.Resource
	roles         []*fs.Role

	disks       []fs.Disk
	defaultDisk fs.Disk
	services    *services.Services

	mailClients       []fs.Mailer
	defaultMailClient fs.Mailer

	setupToken          string
	startupMessages     []string
	statics             []*fs.StaticFs
	openAPISpec         []byte
	authProviders       map[string]fs.AuthProvider
	jwtCustomClaimsFunc fs.JwtCustomClaimsFunc
	trustedProxies      []netip.Prefix
}

func New(config *fs.Config) (_ *App, err error) {
	a := &App{
		config:        config.Clone(),
		disks:         []fs.Disk{},
		roles:         []*fs.Role{},
		authProviders: map[string]fs.AuthProvider{},
	}

	if a.wd, err = os.Getwd(); err != nil {
		return nil, err
	}

	if err := a.prepareConfig(); err != nil {
		return nil, err
	}

	if err = a.init(); err != nil {
		return nil, err
	}

	return a, nil
}

func (a *App) SystemSchemas() []any {
	return append(fs.SystemSchemaTypes, a.config.SystemSchemas...)
}

func (a *App) AddResource(resource *fs.Resource) {
	a.resources.Add(resource)
}

func (a *App) AddMiddlewares(middlewares ...fs.Middleware) {
	a.resources.Middlewares = append(
		a.resources.Middlewares,
		middlewares...,
	)
}

func (a *App) OnPreResolve(middlewares ...fs.Middleware) {
	a.config.Hooks.PreResolve = append(
		a.config.Hooks.PreResolve,
		middlewares...,
	)
}

func (a *App) OnPostResolve(middlewares ...fs.Middleware) {
	a.config.Hooks.PostResolve = append(
		a.config.Hooks.PostResolve,
		middlewares...,
	)
}

func (a *App) OnPreDBQuery(hooks ...db.PreDBQuery) {
	a.config.Hooks.DBHooks.PreDBQuery = append(
		a.config.Hooks.DBHooks.PreDBQuery,
		hooks...,
	)
}

func (a *App) OnPostDBQuery(hooks ...db.PostDBQuery) {
	a.config.Hooks.DBHooks.PostDBQuery = append(
		a.config.Hooks.DBHooks.PostDBQuery,
		hooks...,
	)
}

func (a *App) OnPreDBExec(hooks ...db.PreDBExec) {
	a.config.Hooks.DBHooks.PreDBExec = append(
		a.config.Hooks.DBHooks.PreDBExec,
		hooks...,
	)
}

func (a *App) OnPostDBExec(hooks ...db.PostDBExec) {
	a.config.Hooks.DBHooks.PostDBExec = append(
		a.config.Hooks.DBHooks.PostDBExec,
		hooks...,
	)
}

func (a *App) OnPreDBCreate(hooks ...db.PreDBCreate) {
	a.config.Hooks.DBHooks.PreDBCreate = append(
		a.config.Hooks.DBHooks.PreDBCreate,
		hooks...,
	)
}

func (a *App) OnPostDBCreate(hooks ...db.PostDBCreate) {
	a.config.Hooks.DBHooks.PostDBCreate = append(
		a.config.Hooks.DBHooks.PostDBCreate,
		hooks...,
	)
}

func (a *App) OnPreDBUpdate(hooks ...db.PreDBUpdate) {
	a.config.Hooks.DBHooks.PreDBUpdate = append(
		a.config.Hooks.DBHooks.PreDBUpdate,
		hooks...,
	)
}

func (a *App) OnPostDBUpdate(hooks ...db.PostDBUpdate) {
	a.config.Hooks.DBHooks.PostDBUpdate = append(
		a.config.Hooks.DBHooks.PostDBUpdate,
		hooks...,
	)
}

func (a *App) OnPreDBDelete(hooks ...db.PreDBDelete) {
	a.config.Hooks.DBHooks.PreDBDelete = append(
		a.config.Hooks.DBHooks.PreDBDelete,
		hooks...,
	)
}

func (a *App) OnPostDBDelete(hooks ...db.PostDBDelete) {
	a.config.Hooks.DBHooks.PostDBDelete = append(
		a.config.Hooks.DBHooks.PostDBDelete,
		hooks...,
	)
}

func (a *App) OnPreUserRegister(hooks ...fs.PreUserRegisterHook) {
	a.config.Hooks.PreUserRegister = append(
		a.config.Hooks.PreUserRegister,
		hooks...,
	)
}

func (a *App) SetJwtCustomClaimsFunc(jwtCustomClaimsFunc fs.JwtCustomClaimsFunc) {
	a.jwtCustomClaimsFunc = jwtCustomClaimsFunc
}

func (a *App) JwtCustomClaimsFunc() fs.JwtCustomClaimsFunc {
	return a.jwtCustomClaimsFunc
}

func (a *App) Name() string {
	return a.config.AppName
}

func (a *App) Config() *fs.Config {
	return a.config
}

func (a *App) GetAuthProvider(name string) fs.AuthProvider {
	return a.authProviders[name]
}

func (a *App) Key() string {
	return a.config.AppKey
}

func (a *App) Dir() string {
	return a.dir
}

func (a *App) SchemaBuilder() *schema.Builder {
	return a.schemaBuilder
}

func (a *App) DB() db.Client {
	return a.config.DB
}

func (a *App) API() *fs.Resource {
	return a.api
}

func (a *App) Logger() logger.Logger {
	return a.config.Logger
}

func (a *App) Resources() *fs.ResourcesManager {
	return a.resources
}

func (a *App) Roles() []*fs.Role {
	a.rolesMu.RLock()
	defer a.rolesMu.RUnlock()

	return a.roles
}

func (a *App) Hooks() *fs.Hooks {
	return a.config.Hooks
}

func (a *App) Services() *services.Services {
	return a.services
}

func (a *App) Disks() []fs.Disk {
	return a.disks
}

func (a *App) Disk(names ...string) fs.Disk {
	if len(names) == 0 {
		return a.defaultDisk
	}

	for _, disk := range a.disks {
		if disk.Name() == names[0] {
			return disk
		}
	}

	return nil
}

func (a *App) Mailer(names ...string) fs.Mailer {
	if len(names) == 0 {
		return a.defaultMailClient
	}

	for _, mailClient := range a.mailClients {
		if mailClient.Name() == names[0] {
			return mailClient
		}
	}

	return nil
}

func (a *App) Mailers() []fs.Mailer {
	return a.mailClients
}

func (a *App) EmailTemplates() *fs.EmailTemplates {
	if a.config.MailConfig == nil {
		return nil
	}
	return a.config.MailConfig.Templates
}

func (a *App) Reload(ctx context.Context, dbChanges *db.Changes) (err error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if err = a.createSchemaBuilder(); err != nil {
		return err
	}

	newDB, err := a.DB().Reload(ctx, a.schemaBuilder, dbChanges, a.config.DBConfig.DisableForeignKeys)
	if err != nil {
		return err
	}

	if a.DB() != nil && a.DB().Close() != nil {
		return err
	}

	a.config.DB = newDB

	if _, err := a.CreateOpenAPISpec(true); err != nil {
		return err
	}

	return nil
}

// UpdateCache updates the application cache.
// It fetches all roles from the database and stores them in the cache. The cache
// stays as it is if a role is invalid.
func (a *App) UpdateCache(ctx context.Context) error {
	// An update that read older roles must not finish last.
	a.updateCacheMu.Lock()
	defer a.updateCacheMu.Unlock()

	roles, err := db.Builder[*fs.Role](a.DB()).Select(
		"id",
		"name",
		"description",
		"root",
		"rule",
		"permissions",
		entity.FieldCreatedAt,
		entity.FieldUpdatedAt,
		entity.FieldDeletedAt,
	).Get(ctx)
	if err != nil {
		return err
	}

	// Apply permission overrides from environment configuration
	if a.config.RolePermissionSettings != nil {
		a.applyPermissionOverrides(roles)
	}

	for _, role := range roles {
		if err := role.Compile(); err != nil {
			return err
		}

		for _, permission := range role.Permissions {
			if err := permission.Compile(); err != nil {
				return err
			}
		}
	}

	a.rolesMu.Lock()
	a.roles = roles
	a.rolesMu.Unlock()

	return nil
}

// applyPermissionOverrides merges permissions from environment configuration
// into the roles loaded from the database. Environment permissions take precedence.
func (a *App) applyPermissionOverrides(roles []*fs.Role) {
	for _, roleConfig := range a.config.RolePermissionSettings.Roles {
		var targetRole *fs.Role
		for _, role := range roles {
			if role.Name == roleConfig.Name {
				targetRole = role
				break
			}
		}

		if targetRole == nil {
			a.Logger().Warn(fmt.Sprintf("ROLE_PERMISSION_SETTINGS: role '%s' not found in database, skipping", roleConfig.Name))
			continue
		}

		// Merge/override permissions
		for _, permConfig := range roleConfig.Permissions {
			overridden := false
			for i, existingPerm := range targetRole.Permissions {
				if existingPerm.Resource == permConfig.Resource {
					// Override existing permission
					targetRole.Permissions[i].Value = permConfig.Value
					targetRole.Permissions[i].Modifier = permConfig.Modifier
					overridden = true
					break
				}
			}
			if !overridden {
				// Add new permission
				targetRole.Permissions = append(targetRole.Permissions, &fs.Permission{
					RoleID:   targetRole.ID,
					Resource: permConfig.Resource,
					Value:    permConfig.Value,
					Modifier: permConfig.Modifier,
				})
			}
		}
	}
}

// CreateOpenAPISpec generates the openapi spec for the app.
func (a *App) CreateOpenAPISpec(overrides ...bool) ([]byte, error) {
	overrides = append(overrides, false)

	if a.openAPISpec == nil || overrides[0] {
		s, err := openapi.NewSpec(&openapi.OpenAPISpecConfig{
			BaseURL:       a.config.BaseURL,
			Resources:     a.Resources(),
			SchemaBuilder: a.schemaBuilder,
		})

		if err != nil {
			return nil, err
		}

		a.openAPISpec = s.Spec()
	}

	return a.openAPISpec, nil
}

func (a *App) Start() error {
	addr := ":" + a.config.Port
	if err := a.resources.Init(); err != nil {
		return err
	}

	// Start the audit-trail retention cleanup loop (no-op if disabled or
	// retention is non-positive).
	if a.config.AuditConfig.IsEnabled() {
		a.services.Activity().StartRetentionCleanup(a.config.AuditConfig.RetentionDays)
	}

	if !a.config.HideResourcesInfo {
		a.resources.Print()
	}

	a.restResolver = rs.NewRestfulResolver(&rs.ResolverConfig{
		ResourceManager:    a.resources,
		Logger:             a.Logger(),
		StaticFSs:          a.statics,
		MaxRequestBodySize: a.config.MaxRequestBodySize,
		TrustedProxies:     a.trustedProxies,
	})

	fmt.Printf("\n")
	for _, msg := range a.startupMessages {
		color.Green("> %s", msg)
	}
	fmt.Printf("\n")

	return a.restResolver.Start(addr)
}

func (a *App) HTTPAdaptor() (http.HandlerFunc, error) {
	if err := a.resources.Init(); err != nil {
		return nil, err
	}

	if !a.config.HideResourcesInfo {
		a.resources.Print()
	}

	a.restResolver = rs.NewRestfulResolver(&rs.ResolverConfig{
		ResourceManager:    a.resources,
		Logger:             a.Logger(),
		StaticFSs:          a.statics,
		MaxRequestBodySize: a.config.MaxRequestBodySize,
		TrustedProxies:     a.trustedProxies,
	})

	fmt.Printf("\n")
	for _, msg := range a.startupMessages {
		color.Green("> %s", msg)
	}
	fmt.Printf("\n")

	return a.restResolver.HTTPAdaptor()
}

func (a *App) Shutdown() error {
	if a.services != nil {
		a.services.Activity().StopRetentionCleanup()
	}

	if a.DB() != nil {
		if err := a.DB().Close(); err != nil {
			return err
		}
	}

	if a.restResolver != nil {
		if err := a.restResolver.Shutdown(); err != nil {
			return err
		}
	}

	return nil
}

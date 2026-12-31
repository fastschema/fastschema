package fastschema

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/openapi"
	"github.com/fastschema/fastschema/pkg/outbound"
	rs "github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/fastschema/fastschema/plugins"
	"github.com/fastschema/fastschema/schema"
	"github.com/fastschema/fastschema/services"
	"github.com/fatih/color"
)

var (
	_       fs.App = (*App)(nil)
	Version string = "0.0.0"
)

// defaultShutdownTimeout is in seconds.
const defaultShutdownTimeout = 10

type App struct {
	mu               sync.Mutex
	clientMu         sync.RWMutex    // protects config.DB and schemaBuilder, which Reload replaces
	rolesMu          sync.RWMutex    // protects roles
	updateCacheMu    sync.Mutex      // held while the roles are loaded
	modifierWarnings map[string]bool // permissions with a modifier that were already reported
	rootGuestWarning bool            // the role of guests with the flag "root" was already reported
	config           *fs.Config
	wd               string
	dir              string
	envFile          string
	dataDir          string
	logDir           string
	publicDir        string
	schemasDir       string
	migrationDir     string
	pluginsDir       string
	schemaStore      schemastore.Store
	schemaClient     db.Client     // connected before the schemas are known, see openSchemaDatabase
	schemaImport     *schemaImport // set by ImportSchemas
	schemaBuilder    *schema.Builder
	restResolver     *rs.RestfulResolver
	resources        *fs.ResourcesManager
	api              *fs.Resource
	roles            []*fs.Role

	disks       []fs.Disk
	defaultDisk fs.Disk
	services    *services.Services

	mailClients       []fs.Mailer
	defaultMailClient fs.Mailer

	setupToken          string
	startupMessages     []string
	statics             []*fs.StaticFs
	openAPIMu           sync.Mutex // held while openAPISpec is used
	openAPISpec         []byte
	authProviders       map[string]fs.AuthProvider
	jwtCustomClaimsFunc fs.JwtCustomClaimsFunc
	trustedProxies      []netip.Prefix
	cors                *rs.CORS
	webSocketOrigins    []string
	outboundClient      *outbound.Client
	pluginsManager      *plugins.Manager
	migrationsNeeded    bool // the roles could not be read, see finishInit

	serverMu           sync.Mutex // held while the server is created or shut down
	shutdownOnce       sync.Once
	shutdownDone       chan struct{} // closed when Shutdown is finished
	shutdownErr        error
	closeLogger        func() error // set if the app created the logger
	stopSessionCleanup func()
	stopWebhookCleanup func()
	stopVersionCleanup func()
	stopping           atomic.Bool
	readiness          *readiness
}

func New(config *fs.Config) (*App, error) {
	return newApp(config, nil)
}

func newApp(config *fs.Config, schemaImport *schemaImport) (_ *App, err error) {
	a := &App{
		config:        config.Clone(),
		schemaImport:  schemaImport,
		disks:         []fs.Disk{},
		roles:         []*fs.Role{},
		authProviders: map[string]fs.AuthProvider{},
		shutdownDone:  make(chan struct{}),
	}
	a.readiness = &readiness{client: a.DB, report: a.reportReadiness}

	defer func() {
		if err != nil {
			a.closeAfterFailedInit(config.DB == nil)
		}
	}()

	if a.wd, err = os.Getwd(); err != nil {
		return nil, err
	}

	if err = a.prepareConfig(); err != nil {
		return nil, err
	}

	if err = a.init(); err != nil {
		return nil, err
	}

	return a, nil
}

// closeAfterFailedInit closes what New has opened, because the caller gets no app
// to shut down.
func (a *App) closeAfterFailedInit(ownDB bool) {
	if a.schemaStore != nil {
		a.schemaStore.Close()
	}
	if a.schemaClient != nil {
		_ = a.schemaClient.Close()
	}

	if ownDB && a.DB() != nil {
		_ = a.DB().Close()
	}

	if a.closeLogger != nil {
		_ = a.closeLogger()
	}
}

func (a *App) SystemSchemas() []any {
	schemas := slices.Concat(fs.SystemSchemaTypes, a.config.SystemSchemas)
	if a.config.BackupConfig.IsEnabled() {
		schemas = append(schemas, fs.Backup{})
	}

	return schemas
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
	a.clientMu.RLock()
	defer a.clientMu.RUnlock()

	return a.schemaBuilder
}

// SchemaStore returns where the schemas are read from and written to.
func (a *App) SchemaStore() schemastore.Store {
	return a.schemaStore
}

func (a *App) DB() db.Client {
	a.clientMu.RLock()
	defer a.clientMu.RUnlock()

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

	newSchemaBuilder, err := a.newSchemaBuilder(ctx)
	if err != nil {
		return err
	}

	if a.schemaStore != nil {
		dbChanges = a.schemaStore.Changes(dbChanges)
	}
	newDB, err := reloadClient(ctx, a.DB(), a.config.DBConfig, newSchemaBuilder, dbChanges)
	if err != nil {
		return err
	}

	a.clientMu.Lock()
	a.config.DB, a.schemaBuilder = newDB, newSchemaBuilder
	a.clientMu.Unlock()

	// The next request for the spec generates it.
	a.openAPIMu.Lock()
	a.openAPISpec = nil
	a.openAPIMu.Unlock()

	a.storeReloadedSchemas(ctx)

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
		a.warnAboutRootGuest(role)

		for _, permission := range role.Permissions {
			if err := permission.Compile(); err != nil {
				return err
			}
			a.warnAboutModifier(role, permission)
		}
	}

	a.rolesMu.Lock()
	a.roles = roles
	a.rolesMu.Unlock()

	return nil
}

// warnAboutRootGuest reports once that requests without an account have all permissions.
func (a *App) warnAboutRootGuest(role *fs.Role) {
	if !role.Root || role.Name != fs.RoleGuest.Name || a.rootGuestWarning {
		return
	}
	a.rootGuestWarning = true

	a.Logger().Warn(fmt.Sprintf(
		"The role '%s' has the flag 'root': everybody without an account can read and change everything. Remove the flag",
		role.Name,
	))
}

// warnAboutModifier reports a permission with a modifier, once per permission. Only the
// value of a permission is evaluated, so such a permission can allow more than expected.
func (a *App) warnAboutModifier(role *fs.Role, permission *fs.Permission) {
	switch strings.TrimSpace(permission.Modifier) {
	case "", "null", `""`:
		return
	}

	key := role.Name + "/" + permission.Resource
	if a.modifierWarnings[key] {
		return
	}
	if a.modifierWarnings == nil {
		a.modifierWarnings = map[string]bool{}
	}
	a.modifierWarnings[key] = true

	a.Logger().Warn(fmt.Sprintf(
		"The modifier of permission '%s' of role '%s' has no effect. Move its rule to the value of the permission",
		permission.Resource, role.Name,
	))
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

// CreateOpenAPISpec returns the openapi spec for the app. It is generated if the
// schemas changed since the last call, or if the override is true.
func (a *App) CreateOpenAPISpec(overrides ...bool) ([]byte, error) {
	a.openAPIMu.Lock()
	defer a.openAPIMu.Unlock()

	overrides = append(overrides, false)

	if a.openAPISpec == nil || overrides[0] {
		// The document does not have all resources, and it has some of its own.
		resources := a.Resources().Clone()
		if a.config.MCPConfig.IsEnabled() {
			// Its messages are described by its own protocol.
			resources.Find("api").Remove("mcp")
		}

		s, err := openapi.NewSpec(&openapi.OpenAPISpecConfig{
			BaseURL:       a.config.BaseURL,
			Resources:     resources,
			SchemaBuilder: a.SchemaBuilder(),
		})

		if err != nil {
			return nil, err
		}

		a.openAPISpec = s.Spec()
	}

	return a.openAPISpec, nil
}

// Start serves requests until the app is shut down with Shutdown or, unless
// Config.DisableSignalHandling is set, by SIGINT or SIGTERM. It returns when the
// shutdown is finished, so the process can exit then.
func (a *App) Start() error {
	addr := ":" + a.config.Port
	if err := a.prepareServer(); err != nil {
		return err
	}

	if !a.config.DisableSignalHandling {
		defer a.shutdownOnSignal()()
	}

	var err error
	if !a.stopping.Load() {
		err = a.restResolver.Start(addr)
	}
	if a.stopping.Load() {
		// The server returns as soon as it does not accept connections anymore.
		<-a.shutdownDone
		return errors.Join(err, a.shutdownErr)
	}

	return err
}

// prepareServer creates the server of Start.
func (a *App) prepareServer() error {
	a.serverMu.Lock()
	defer a.serverMu.Unlock()

	if err := a.finishInit(); err != nil {
		return err
	}

	if err := a.resources.Init(); err != nil {
		return err
	}

	a.startCleanup()

	if !a.config.HideResourcesInfo {
		a.resources.Print()
	}

	a.restResolver = rs.NewRestfulResolver(&rs.ResolverConfig{
		ResourceManager:    a.resources,
		Logger:             a.Logger(),
		StaticFSs:          a.statics,
		MaxRequestBodySize: a.config.MaxRequestBodySize,
		TrustedProxies:     a.trustedProxies,
		CORS:               a.cors,

		WebSocketOrigins:        a.webSocketOrigins,
		MaxWebSocketConnections: a.config.MaxWebSocketConnections,

		Ready: a.isReady,
	})

	fmt.Printf("\n")
	for _, msg := range a.startupMessages {
		color.Green("> %s", msg)
	}
	fmt.Printf("\n")

	return nil
}

// shutdownOnSignal shuts the app down on the first SIGINT or SIGTERM. A second
// signal ends the process at once. The returned function stops listening.
func (a *App) shutdownOnSignal() func() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	started := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			stop()
			_ = a.Shutdown() // Start returns the error.
		case <-started:
		}
	}()

	return func() {
		close(started)
		stop()
	}
}

// startCleanup removes old data and runs the jobs of plugins in the background until the
// app is shut down. The caller holds serverMu.
func (a *App) startCleanup() {
	if a.stopSessionCleanup != nil || a.stopping.Load() {
		return
	}

	a.stopSessionCleanup = a.services.Auth().StartSessionCleanup(a.Logger())

	// No-op if the retention is non-positive.
	if a.config.AuditConfig.IsEnabled() {
		a.services.Activity().StartRetentionCleanup(a.config.AuditConfig.RetentionDays)
	}

	a.services.Webhook().Start()
	a.stopWebhookCleanup = a.services.Webhook().StartCleanup()
	a.stopVersionCleanup = a.services.Version().StartCleanup()
	a.services.Job().Start()
	a.services.Backup().Start()
}

// HTTPAdaptor returns a handler that serves the app with the server of the caller.
// Shutdown stops the background work and closes the database. Config.MaxRequestBodySize
// is the limit of a request, as with Start.
func (a *App) HTTPAdaptor() (http.HandlerFunc, error) {
	a.serverMu.Lock()
	defer a.serverMu.Unlock()

	if err := a.finishInit(); err != nil {
		return nil, err
	}

	if err := a.resources.Init(); err != nil {
		return nil, err
	}

	a.startCleanup()

	if !a.config.HideResourcesInfo {
		a.resources.Print()
	}

	a.restResolver = rs.NewRestfulResolver(&rs.ResolverConfig{
		ResourceManager:    a.resources,
		Logger:             a.Logger(),
		StaticFSs:          a.statics,
		MaxRequestBodySize: a.config.MaxRequestBodySize,
		TrustedProxies:     a.trustedProxies,
		CORS:               a.cors,

		WebSocketOrigins:        a.webSocketOrigins,
		MaxWebSocketConnections: a.config.MaxWebSocketConnections,

		Ready: a.isReady,
	})

	fmt.Printf("\n")
	for _, msg := range a.startupMessages {
		color.Green("> %s", msg)
	}
	fmt.Printf("\n")

	return a.restResolver.HTTPAdaptor()
}

// Shutdown stops accepting requests, waits up to Config.ShutdownTimeout for the
// running ones and closes the database after that. If it is called again, it
// waits for the same result.
//
// The requests of an app that is served with HTTPAdaptor belong to the server of
// the caller, which has to be shut down first.
func (a *App) Shutdown() error {
	a.shutdownOnce.Do(func() {
		a.stopping.Store(true)
		defer close(a.shutdownDone)
		a.shutdownErr = a.shutdown()
	})
	<-a.shutdownDone

	return a.shutdownErr
}

func (a *App) shutdown() (err error) {
	a.serverMu.Lock()
	defer a.serverMu.Unlock()

	if a.services != nil {
		a.services.Activity().StopRetentionCleanup()
	}
	if a.stopSessionCleanup != nil {
		a.stopSessionCleanup()
	}
	if a.stopWebhookCleanup != nil {
		a.stopWebhookCleanup()
	}
	if a.stopVersionCleanup != nil {
		a.stopVersionCleanup()
	}

	ctx, cancel := context.Background(), func() {}
	if timeout := a.config.ShutdownTimeout; timeout >= 0 {
		if timeout == 0 {
			timeout = defaultShutdownTimeout
		}
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	}
	defer cancel()

	if a.services != nil {
		// Nothing here waits for the database, which may not answer: the server has to stop
		// in any case. Stop waits for both.
		go a.services.Webhook().StopClaiming()
		a.services.Job().StopScheduling()
		go a.services.Backup().Stop()
	}

	if a.restResolver != nil {
		if err = a.restResolver.ShutdownWithContext(ctx); err != nil {
			err = fmt.Errorf("shutdown server: %w", err)
		}
	}

	if a.services != nil {
		a.services.Job().Stop(ctx)
		a.services.Backup().Stop()
		a.services.Webhook().Stop(ctx)
		a.services.File().StopThumbnails(ctx)
		a.services.Auth().StopAPIKeyUses()
	}

	if a.outboundClient != nil {
		a.outboundClient.CloseIdleConnections()
	}

	if a.schemaStore != nil {
		a.schemaStore.Close()
	}

	if a.DB() != nil {
		err = errors.Join(err, a.DB().Close())
	}

	if a.closeLogger != nil {
		err = errors.Join(err, a.closeLogger())
	}

	return err
}

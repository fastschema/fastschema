package fastschema

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/mailer"
	"github.com/fastschema/fastschema/pkg/rclonefs"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/pkg/zaplogger"
	"github.com/fastschema/fastschema/plugins"
	schemaservice "github.com/fastschema/fastschema/services/schema"
	ts "github.com/fastschema/fastschema/services/tool"
	"github.com/joho/godotenv"
)

func init() {
	fs.RegisterAuthProviderMaker(auth.ProviderLocal, auth.NewLocalAuthProvider)
	fs.RegisterAuthProviderMaker(auth.ProviderGithub, auth.NewGithubAuthProvider)
	fs.RegisterAuthProviderMaker(auth.ProviderGoogle, auth.NewGoogleAuthProvider)
}

func (a *App) init() (err error) {
	if err = a.prepareOutbound(); err != nil {
		return err
	}

	if err = a.preparePlugins(); err != nil {
		return err
	}

	if err = a.prepareSchemas(); err != nil {
		return err
	}

	if a.pluginsManager, err = plugins.NewManager(a, a.pluginsDir, nil); err != nil {
		return err
	}

	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, string(debug.Stack()))
		}
		if err == nil && !a.migrationsNeeded {
			err = a.pluginsManager.Init()
		}
	}()

	if err = a.pluginsManager.Config(); err != nil {
		return err
	}

	if err = a.createDisks(); err != nil {
		return err
	}

	if err = a.prepareBackups(); err != nil {
		return err
	}

	if err = a.createLogger(); err != nil {
		return err
	}

	if err := a.createAuthProviders(); err != nil {
		return err
	}

	if err = a.createSchemaBuilder(); err != nil {
		return err
	}

	a.createAuditConfig()

	if err = a.prepareWebhooks(); err != nil {
		return err
	}

	if err = a.prepareContent(); err != nil {
		return err
	}

	a.prepareMCP()

	a.createServices()

	a.configureJobs()
	a.configureBackups()

	a.createResources()

	if err = a.createDBClient(); err != nil {
		return err
	}
	schemaservice.WarnInvalidDefaults(a.Logger(), a.DB(), a.schemaBuilder.Schemas()...)

	// An app that is not started with Start can also change content.
	if !a.migrationsNeeded {
		a.services.Webhook().Refresh(context.Background())
	}

	if err := a.createMailClients(); err != nil {
		return err
	}

	// if a local disk has a public path, then add it to the statics
	for _, disk := range a.disks {
		publicPath := disk.LocalPublicPath()
		if publicPath != "" {
			a.startupMessages = append(
				a.startupMessages,
				fmt.Sprintf("Serving files from disk [%s:%s] at %s", disk.Name(), publicPath, disk.Root()),
			)

			// Publishing a disk at the root path puts uploads in the same URL space
			// as every route. API routes are matched first so they cannot be shadowed,
			// but any file uploaded under a name that collides with a future route is
			// served in its place. Valid, and worth saying out loud.
			if publicPath == "/" {
				a.startupMessages = append(
					a.startupMessages,
					fmt.Sprintf("Disk [%s] is published at the root path. Uploaded files share the "+
						"URL space of the app routes. Consider a dedicated path such as /files", disk.Name()),
				)
			}

			a.statics = append(a.statics, &fs.StaticFs{
				BasePath: publicPath,
				RootDir:  disk.Root(),
				Config: &fs.StaticConfig{
					Compress:  true,
					ByteRange: true,
					Browse:    false,
					Untrusted: true,
				},
			})
		}
	}

	if !a.migrationsNeeded {
		if err = a.createSetupPage(); err != nil {
			return err
		}
	}

	a.statics = append(a.statics, &fs.StaticFs{
		BasePath: "/" + a.config.DashBaseName,
		RootFS:   embedDashStatic.HTTP(),
		FSPrefix: "dash",
		// The dash is a single-page application with one index.html entry.
		// Serve it as the fallback so deep links and hard navigations such as
		// /dash/setup/?token=... resolve to the SPA instead of returning 404.
		NotFoundFile: "dash/index.html",
	})

	return nil
}

// setDirs sets the paths, but creates nothing.
func (a *App) setDirs() {
	a.getAppDir()
	a.dataDir = path.Join(a.dir, "data")
	a.logDir = path.Join(a.dataDir, "logs")
	a.publicDir = path.Join(a.dataDir, "public")
	a.schemasDir = path.Join(a.dataDir, "schemas")
	a.migrationDir = path.Join(a.dataDir, "migrations")
	a.pluginsDir = path.Join(a.dataDir, "plugins")
}

func (a *App) prepareConfig() (err error) {
	a.setDirs()
	envFile := path.Join(a.dataDir, ".env")

	if err = utils.MkDirs(
		a.logDir,
		a.publicDir,
		a.schemasDir,
		a.migrationDir,
	); err != nil {
		return err
	}

	if utils.IsFileExists(envFile) {
		a.envFile = envFile
		if err := godotenv.Load(envFile); err != nil {
			return err
		}
	}

	if a.config.Hooks == nil {
		a.config.Hooks = &fs.Hooks{
			DBHooks:         &db.Hooks{},
			PreResolve:      []fs.Middleware{},
			PostResolve:     []fs.Middleware{},
			PreUserRegister: []fs.PreUserRegisterHook{},
		}
	}

	if a.config.AppKey == "" {
		a.config.AppKey = utils.Env("APP_KEY")
	}

	if a.config.AppName == "" {
		a.config.AppName = utils.Env("APP_NAME", "FastSchema")
	}

	// White-label brand, populated from env so a single embedded binary can be
	// rebranded per deployment without rebuilding the dash bundle.
	if a.config.BrandName == "" {
		a.config.BrandName = utils.Env("APP_BRAND_NAME")
	}

	if a.config.BrandDescription == "" {
		a.config.BrandDescription = utils.Env("APP_BRAND_DESCRIPTION")
	}

	if a.config.BrandLogo == "" {
		a.config.BrandLogo = utils.Env("APP_BRAND_LOGO")
	}

	if a.config.BrandFavicon == "" {
		a.config.BrandFavicon = utils.Env("APP_BRAND_FAVICON")
	}

	if a.config.MaxRequestBodySize == 0 {
		a.config.MaxRequestBodySize = utils.EnvInt("MAX_REQUEST_BODY_SIZE", 4*1024*1024) // 4MB
	}

	if a.config.ShutdownTimeout == 0 {
		a.config.ShutdownTimeout = utils.EnvInt("APP_SHUTDOWN_TIMEOUT")
	}

	if a.config.PluginTimeout == 0 {
		a.config.PluginTimeout = utils.EnvInt("APP_PLUGIN_TIMEOUT")
	}

	if err := a.prepareHTTP(); err != nil {
		return err
	}

	if a.config.Port == "" {
		a.config.Port = utils.Env("APP_PORT", "8000")
	}

	if a.config.BaseURL == "" {
		a.config.BaseURL = utils.Env("APP_BASE_URL")
	}

	if a.config.DashURL == "" {
		a.config.DashURL = utils.Env("APP_DASH_URL")
	}

	if a.config.APIBaseName == "" {
		a.config.APIBaseName = utils.Env("APP_API_BASE_NAME", "api")
	}

	if a.config.DashBaseName == "" {
		a.config.DashBaseName = utils.Env("APP_DASH_BASE_NAME", "dash")
	}

	// The dash is mounted at /<DashBaseName> and the API at /<APIBaseName>. Equal
	// names would mount the dash SPA fallback over the whole API namespace, which
	// answers every unmatched GET with HTML instead of the API response.
	if a.config.DashBaseName == a.config.APIBaseName {
		return fmt.Errorf(
			"APP_DASH_BASE_NAME and APP_API_BASE_NAME are both %q; "+
				"the dash would be served over the API namespace. Use different names",
			a.config.DashBaseName,
		)
	}

	if a.config.BaseURL == "" {
		a.config.BaseURL = "http://localhost:" + a.config.Port
	}

	if a.config.DashURL == "" {
		a.config.DashURL = fmt.Sprintf("%s/%s", a.config.BaseURL, a.config.DashBaseName)
	}

	if err := a.prepareWebSockets(); err != nil {
		return err
	}

	if a.config.AppKey == "" {
		a.config.AppKey = utils.RandomString(32)
		if err := utils.AppendFile(
			envFile,
			fmt.Sprintf("APP_KEY=%s\n", a.config.AppKey),
		); err != nil {
			return err
		}

		a.startupMessages = append(
			a.startupMessages,
			"APP_KEY is not set. A new key is generated and saved to "+envFile,
		)
	}

	// APP_KEY is the AES key for built-in encryption (email-change tokens,
	// social-login state carriers), which needs a 16, 24, or 32-byte key. Warn at
	// startup on any other length so the cause is visible before encryption fails
	// at request time. The auto-generated key is 32 bytes; an explicit key is
	// left as-is.
	if l := len(a.config.AppKey); l != 16 && l != 24 && l != 32 {
		a.startupMessages = append(
			a.startupMessages,
			fmt.Sprintf("APP_KEY is %d bytes; AES needs 16, 24, or 32. "+
				"Encryption features (email change, social/CLI login) will fail until this is fixed.", l),
		)
	}

	// Parse ROLE_PERMISSION_SETTINGS from environment variable
	if a.config.RolePermissionSettings == nil {
		if envValue := utils.Env("ROLE_PERMISSION_SETTINGS"); envValue != "" {
			if err := json.Unmarshal([]byte(envValue), &a.config.RolePermissionSettings); err != nil {
				return fmt.Errorf("failed to parse ROLE_PERMISSION_SETTINGS: %w", err)
			}
			if err := a.config.RolePermissionSettings.Validate(); err != nil {
				return fmt.Errorf("invalid ROLE_PERMISSION_SETTINGS: %w", err)
			}
		}
	}

	return nil
}

func (a *App) createSetupPage() error {
	setupToken, err := a.GetSetupToken(context.Background())
	if err != nil {
		return err
	}

	if setupToken != "" {
		type setupData struct {
			Token    string `json:"token"`
			Username string `json:"username"`
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		var setupMu sync.Mutex // The app must be set up only once.
		a.api.Add(fs.NewResource("setup", func(c fs.Context, setupData *setupData) (bool, error) {
			setupMu.Lock()
			defer setupMu.Unlock()

			if setupToken == "" {
				return false, errors.BadRequest("Setup token is not available")
			}

			if setupData == nil || subtle.ConstantTimeCompare([]byte(setupData.Token), []byte(setupToken)) != 1 {
				return false, errors.Forbidden("Invalid setup data or token")
			}

			// With local login disabled there is no password root to create; seed
			// the roles only and let the admin-email allowlist grant admin on the
			// first federated login.
			if a.config.AuthConfig != nil && a.config.AuthConfig.DisableLocalLogin {
				if err := ts.SetupRolesOnly(c, a.DB(), a.Logger()); err != nil {
					return false, err
				}
			} else if err := ts.Setup(
				c,
				a.DB(),
				a.Logger(),
				setupData.Username, setupData.Email, setupData.Password,
			); err != nil {
				return false, err
			}

			if err := a.UpdateCache(c); err != nil {
				return false, err
			}

			setupToken = ""
			a.setupToken = ""

			return true, nil
		}, &fs.Meta{
			Post:   "/setup",
			Public: true,
		}))

		setupURL := fmt.Sprintf(
			"%s/setup/?token=%s\033[0m",
			a.config.DashURL,
			setupToken,
		)

		a.startupMessages = append(a.startupMessages, "Visit the following URL to setup the app: "+setupURL)
	}

	return nil
}

// readJSONEnv reads the JSON value of an environment variable. FASTSCHEMA_<name>
// wins over <name>, which is a name that other programs use as well. Many Linux
// systems set MAIL to the path of the mailbox, so a path is ignored.
func (a *App) readJSONEnv(name string, target any) error {
	value := utils.Env("FASTSCHEMA_" + name)
	if value != "" {
		name = "FASTSCHEMA_" + name
	} else if value = utils.Env(name); strings.HasPrefix(value, "/") {
		a.startupMessages = append(a.startupMessages, fmt.Sprintf(
			"%s is ignored because it is a path and not a JSON object. Set FASTSCHEMA_%s to configure FastSchema",
			name, name,
		))
		return nil
	}

	if value == "" {
		return nil
	}

	if err := json.Unmarshal([]byte(value), target); err != nil {
		return fmt.Errorf("%s is not valid: %w", name, err)
	}

	return nil
}

func (a *App) createDisks() (err error) {
	if a.config.StorageConfig == nil {
		if err := a.readJSONEnv("STORAGE", &a.config.StorageConfig); err != nil {
			return err
		}
	}
	if a.config.StorageConfig == nil {
		a.config.StorageConfig = &fs.StorageConfig{}
	}
	if err := a.applyLinkLifetime(); err != nil {
		return err
	}
	if err := a.config.StorageConfig.Thumbnails.Prepare(); err != nil {
		return err
	}

	defaultDiskName := a.config.StorageConfig.DefaultDisk
	// if threre is no disk config, add a default disk
	if a.config.StorageConfig.Disks == nil {
		if defaultDiskName == "" {
			defaultDiskName = "public"
		}
		a.config.StorageConfig.Disks = []*fs.DiskConfig{{
			Name:       "public",
			Driver:     "local",
			PublicPath: "/files",
			BaseURL:    a.config.BaseURL + "/files",
			Root:       a.publicDir,
		}}
	}

	if a.disks, err = rclonefs.NewFromConfig(a.config.StorageConfig.Disks, a.dataDir); err != nil {
		return err
	}

	foundDefaultDisk := false
	for _, disk := range a.disks {
		if disk.Name() == defaultDiskName {
			a.defaultDisk = disk
			foundDefaultDisk = true
			break
		}
	}

	if defaultDiskName != "" && !foundDefaultDisk {
		return fmt.Errorf("default disk [%s] not found", defaultDiskName)
	}

	if a.defaultDisk == nil && len(a.disks) > 0 {
		a.defaultDisk = a.disks[0]
	}

	return nil
}

func (a *App) createLogger() (err error) {
	if a.config.Logger != nil {
		return nil
	}

	if a.config.LoggerConfig == nil {
		a.config.LoggerConfig = &logger.Config{
			Development: utils.Env("APP_ENV", "development") == "development",
			LogFile:     path.Join(a.logDir, "app.log"),
			Level:       utils.Env("LOG_LEVEL"),
			MaxSize:     utils.EnvInt("LOG_MAX_SIZE"),
			MaxBackups:  utils.EnvInt("LOG_MAX_BACKUPS"),
		}
	}

	zapLogger, err := zaplogger.NewZapLogger(a.config.LoggerConfig)
	if err != nil {
		return err
	}
	a.config.Logger, a.closeLogger = zapLogger, zapLogger.Close

	return nil
}

// createAuditConfig resolves the audit-trail config from the programmatic
// config, the AUDIT json env, and individual AUDIT_* env overrides, filling in
// defaults. It always leaves a.config.AuditConfig non-nil.
func (a *App) createAuditConfig() {
	if a.config.AuditConfig == nil {
		a.config.AuditConfig = &fs.AuditConfig{RetentionDays: fs.DefaultAuditRetentionDays}
		if err := a.readJSONEnv("AUDIT", a.config.AuditConfig); err != nil {
			a.startupMessages = append(
				a.startupMessages,
				"Invalid AUDIT config env, using defaults: "+err.Error(),
			)
		}
	}

	ac := a.config.AuditConfig

	if env := utils.Env("AUDIT_ENABLED"); env != "" {
		enabled := strings.EqualFold(env, "true")
		ac.Enabled = &enabled
	}

	if utils.Env("AUDIT_RETENTION_DAYS") != "" {
		ac.RetentionDays = utils.EnvInt("AUDIT_RETENTION_DAYS")
	}

	if env := utils.Env("AUDIT_SKIP_SCHEMAS"); env != "" {
		ac.SkipSchemas = splitCSV(env)
	}
	if len(ac.SkipSchemas) == 0 {
		ac.SkipSchemas = fs.DefaultAuditSkipSchemas
	}

	if env := utils.Env("AUDIT_REDACT_FIELDS"); env != "" {
		ac.RedactFields = splitCSV(env)
	}
}

// splitCSV splits a comma-separated env value, trimming spaces and dropping
// empty entries.
func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}

	return out
}

// applyRegistrationPolicyEnv reads AUTH_REG_* env vars and, if any are set,
// populates AuthConfig.Registration. Env values override matching fields of an
// existing (programmatic) policy. NormalizeEmail defaults to true when the
// policy is first created from env.
func (a *App) applyRegistrationPolicyEnv() {
	allowed := splitCSVEnv("AUTH_REG_ALLOWED_DOMAINS")
	blocked := splitCSVEnv("AUTH_REG_BLOCKED_DOMAINS")
	reserved := splitCSVEnv("AUTH_REG_RESERVED_USERNAMES")

	if len(allowed) == 0 && len(blocked) == 0 && len(reserved) == 0 {
		return
	}

	if a.config.AuthConfig.Registration == nil {
		a.config.AuthConfig.Registration = &fs.RegistrationPolicy{NormalizeEmail: true}
	}

	reg := a.config.AuthConfig.Registration
	if len(allowed) > 0 {
		reg.AllowedEmailDomains = allowed
	}
	if len(blocked) > 0 {
		reg.BlockedEmailDomains = blocked
	}
	if len(reserved) > 0 {
		reg.ReservedUsernames = reserved
	}
}

// applyRateLimitConfig reads the AUTH_RATE_LIMIT_* env vars and turns on the
// limit per IP address if the proxies in front of the app are known.
func (a *App) applyRateLimitConfig() {
	if a.config.AuthConfig.RateLimit == nil {
		a.config.AuthConfig.RateLimit = &fs.RateLimitConfig{}
	}

	config := a.config.AuthConfig.RateLimit
	if strings.ToLower(utils.Env("AUTH_RATE_LIMIT_DISABLED")) == "true" {
		config.Disabled = true
	}

	if envValue := utils.EnvInt("AUTH_RATE_LIMIT_IP_ATTEMPTS"); envValue != 0 {
		config.IPAttempts = envValue
	}

	if config.IPAttempts == 0 && len(a.config.TrustedProxies) > 0 {
		config.IPAttempts = 50
	}
}

// prepareHTTP completes the config of trusted proxies and CORS with the environment
// variables.
func (a *App) prepareHTTP() (err error) {
	if len(a.config.TrustedProxies) == 0 {
		a.config.TrustedProxies = splitCSVEnv("APP_TRUSTED_PROXIES")
	}

	if a.trustedProxies, err = restfulresolver.ParseTrustedProxies(a.config.TrustedProxies); err != nil {
		return err
	}

	if a.config.CORSConfig == nil {
		a.config.CORSConfig = &fs.CORSConfig{
			AllowedOrigins:   splitCSVEnv("CORS_ALLOWED_ORIGINS"),
			AllowCredentials: strings.ToLower(utils.Env("CORS_ALLOW_CREDENTIALS")) == "true",
			AllowedMethods:   splitCSVEnv("CORS_ALLOWED_METHODS"),
			AllowedHeaders:   splitCSVEnv("CORS_ALLOWED_HEADERS"),
			MaxAge:           utils.EnvInt("CORS_MAX_AGE"),
		}
	}

	a.cors, err = restfulresolver.ParseCORS(a.config.CORSConfig)
	return err
}

// prepareWebSockets sets the limits of websockets. BaseURL and DashURL must be set.
func (a *App) prepareWebSockets() (err error) {
	if a.config.MaxWebSocketConnections == 0 {
		a.config.MaxWebSocketConnections = utils.EnvInt("APP_MAX_WEBSOCKET_CONNECTIONS")
	}

	if len(a.config.WebSocketOrigins) == 0 {
		a.config.WebSocketOrigins = splitCSVEnv("APP_WEBSOCKET_ORIGINS")
	}

	if a.webSocketOrigins, err = restfulresolver.ParseWebSocketOrigins(a.config.WebSocketOrigins); err != nil {
		return err
	}

	for _, url := range []string{a.config.BaseURL, a.config.DashURL} {
		// The URLs were not checked before, so an invalid one is not an error.
		if origins, err := restfulresolver.ParseWebSocketOrigins([]string{url}); err == nil && url != "*" {
			a.webSocketOrigins = append(a.webSocketOrigins, origins...)
		}
	}

	return nil
}

// splitCSVEnv reads a comma-separated env var into a trimmed, non-empty slice.
func splitCSVEnv(name string) []string {
	raw := utils.Env(name)
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// createAuthConfig completes the auth config with the environment variables.
func (a *App) createAuthConfig() error {
	if a.config.AuthConfig == nil {
		if err := a.readJSONEnv("AUTH", &a.config.AuthConfig); err != nil {
			return err
		}
	}
	if a.config.AuthConfig == nil {
		a.config.AuthConfig = &fs.AuthConfig{}
	}

	// Override with individual environment variables if set
	if envValue := utils.EnvInt("AUTH_ACCESS_TOKEN_LIFETIME"); envValue > 0 {
		a.config.AuthConfig.AccessTokenLifetime = envValue
	}

	if envValue := utils.EnvInt("AUTH_REFRESH_TOKEN_LIFETIME"); envValue > 0 {
		a.config.AuthConfig.RefreshTokenLifetime = envValue
	}

	if strings.ToLower(utils.Env("AUTH_ENABLE_REFRESH_TOKEN")) == "true" {
		a.config.AuthConfig.EnableRefreshToken = true
	}

	if envValue := utils.EnvInt("AUTH_TOKEN_CHECK_CACHE"); envValue != 0 {
		a.config.AuthConfig.TokenCheckCache = envValue
	}

	// OTP configuration
	if strings.ToLower(utils.Env("AUTH_OTP_ENABLED")) == "true" {
		if a.config.AuthConfig.OTP == nil {
			a.config.AuthConfig.OTP = &fs.OTPConfig{}
		}
		a.config.AuthConfig.OTP.Enabled = true
	}

	if envValue := utils.EnvInt("AUTH_OTP_LENGTH"); envValue > 0 {
		if a.config.AuthConfig.OTP == nil {
			a.config.AuthConfig.OTP = &fs.OTPConfig{}
		}
		a.config.AuthConfig.OTP.Length = envValue
	}

	if envValue := utils.EnvInt("AUTH_OTP_EXPIRATION"); envValue > 0 {
		if a.config.AuthConfig.OTP == nil {
			a.config.AuthConfig.OTP = &fs.OTPConfig{}
		}
		a.config.AuthConfig.OTP.Expiration = envValue
	}

	if envValue := utils.EnvInt("AUTH_OTP_MAX_ATTEMPTS"); envValue > 0 {
		if a.config.AuthConfig.OTP == nil {
			a.config.AuthConfig.OTP = &fs.OTPConfig{}
		}
		a.config.AuthConfig.OTP.MaxAttempts = envValue
	}

	a.applyRateLimitConfig()

	// Registration policy (opt-in). Presence of any AUTH_REG_* var activates the
	// built-in policy; programmatic AuthConfig.Registration is honored as-is.
	a.applyRegistrationPolicyEnv()

	// CLI / native-app login (opt-in, gated off by default). Mirrors the OTP
	// precedent: a JSON-configurable struct plus standalone env overrides.
	if strings.ToLower(utils.Env("AUTH_CLI_LOGIN_ENABLED")) == "true" {
		if a.config.AuthConfig.CLILogin == nil {
			a.config.AuthConfig.CLILogin = &fs.CLILoginConfig{}
		}
		a.config.AuthConfig.CLILogin.Enabled = true
	}

	if hosts := splitCSVEnv("AUTH_CLI_ALLOWED_REDIRECT_HOSTS"); len(hosts) > 0 {
		if a.config.AuthConfig.CLILogin == nil {
			a.config.AuthConfig.CLILogin = &fs.CLILoginConfig{}
		}
		a.config.AuthConfig.CLILogin.AllowedRedirectHosts = hosts
	}

	// Federated-only mode: disable password + OTP login. The admin allowlist
	// bootstraps the root account since no password root could sign in.
	if strings.ToLower(utils.Env("AUTH_DISABLE_LOCAL_LOGIN")) == "true" {
		a.config.AuthConfig.DisableLocalLogin = true
	}

	if emails := splitCSVEnv("AUTH_ADMIN_EMAILS"); len(emails) > 0 {
		a.config.AuthConfig.AdminEmails = emails
	}

	a.applyAPIKeyConfig()

	if a.config.AuthConfig.EnabledProviders == nil {
		a.config.AuthConfig.EnabledProviders = []string{}
	}

	if !utils.Contains(a.config.AuthConfig.EnabledProviders, auth.ProviderLocal) {
		a.config.AuthConfig.EnabledProviders = append(
			a.config.AuthConfig.EnabledProviders,
			auth.ProviderLocal,
		)
	}

	return nil
}

// authProviderConfig returns the configuration of a provider. The mails about an
// account lead to the dash, unless the app has its own pages.
func (a *App) authProviderConfig(name string) fs.Map {
	config := a.config.AuthConfig.Providers[name]
	if name != auth.ProviderLocal {
		return config
	}

	dashURL := strings.TrimRight(a.config.DashURL, "/")
	withPages := fs.Map{}
	maps.Copy(withPages, config)
	for key, page := range map[string]string{
		"activation_url":   "/activate",
		"recovery_url":     "/reset-password",
		"email_change_url": "/confirm-email",
	} {
		if fs.MapValue(config, key, "") == "" {
			withPages[key] = dashURL + page
		}
	}

	return withPages
}

func (a *App) createAuthProviders() (err error) {
	if err = a.createAuthConfig(); err != nil {
		return err
	}

	rateLimiter := auth.NewRateLimiter(func() *fs.RateLimitConfig {
		return a.config.AuthConfig.RateLimit
	})
	for _, name := range a.config.AuthConfig.EnabledProviders {
		if _, ok := a.authProviders[name]; ok {
			return fmt.Errorf("auth provider %s is already registered", name)
		}

		provider, err := a.createAuthProvider(name)
		if err != nil {
			return err
		}

		if la, ok := provider.(*auth.LocalProvider); ok {
			la.SetRateLimiter(rateLimiter)
			la.Init(
				a.DB,
				a.Key,
				a.Name,
				func() string {
					return a.config.BaseURL
				},
				a.Mailer,
				a.JwtCustomClaimsFunc,
				func() *fs.OTPConfig {
					return a.config.AuthConfig.OTP
				},
				a.EmailTemplates,
				func(ctx context.Context, in *fs.RegistrationInput) error {
					if a.config.Hooks == nil {
						return nil
					}
					return fs.RunPreUserRegisterHooks(ctx, a.config.Hooks.PreUserRegister, in)
				},
				func() *fs.RegistrationPolicy {
					if a.config.AuthConfig == nil {
						return nil
					}
					return a.config.AuthConfig.Registration
				},
			)
		}

		a.authProviders[name] = provider
	}

	// Initialize OTP provider if enabled
	if a.config.AuthConfig.OTP != nil && a.config.AuthConfig.OTP.Enabled {
		otpProvider, err := fs.CreateAuthProvider(auth.ProviderOTP, nil, "")
		if err != nil {
			return err
		}

		if op, ok := otpProvider.(*auth.OTPProvider); ok {
			op.SetRateLimiter(rateLimiter)
			op.Init(
				a.DB,
				a.Name,
				a.Mailer,
				func() *fs.OTPConfig {
					return a.config.AuthConfig.OTP
				},
			)
		}

		a.authProviders[auth.ProviderOTP] = otpProvider
	}

	// Lockout guard: federated-only mode with no federated provider leaves no way
	// to sign in. Fail fast at startup rather than shipping an unusable instance.
	if a.config.AuthConfig.DisableLocalLogin {
		hasFederated := false
		for name := range a.authProviders {
			if name != auth.ProviderLocal && name != auth.ProviderOTP {
				hasFederated = true
				break
			}
		}
		if !hasFederated {
			return fmt.Errorf(
				"AUTH_DISABLE_LOCAL_LOGIN is set but no federated auth provider is configured; " +
					"the app would have no usable login. Enable at least one social provider or re-enable local login",
			)
		}
	}

	return nil
}

// prepareDBConfig completes the config of the database with the environment variables.
func (a *App) prepareDBConfig() error {
	if a.config.DBConfig == nil {
		a.config.DBConfig = &db.Config{
			Driver:                 utils.Env("DB_DRIVER", "sqlite"),
			Name:                   utils.Env("DB_NAME"),
			User:                   utils.Env("DB_USER"),
			Pass:                   utils.Env("DB_PASS"),
			Host:                   utils.Env("DB_HOST", "localhost"),
			Port:                   utils.Env("DB_PORT"),
			SSLMode:                utils.Env("DB_SSLMODE"),
			SQLiteJournalMode:      utils.Env("DB_SQLITE_JOURNAL_MODE"),
			SQLiteCacheSize:        utils.EnvInt("DB_SQLITE_CACHE_SIZE"),
			LogQueries:             utils.Env("DB_LOGGING", "false") == "true",
			DisableForeignKeys:     utils.Env("DB_DISABLE_FOREIGN_KEYS", "false") == "true",
			UseSoftDeletes:         utils.Env("DB_USE_SOFT_DELETES", "false") == "true",
			MigrationMode:          utils.Env("DB_MIGRATION_MODE"),
			MigrationDropUnmanaged: utils.Env("DB_MIGRATION_DROP_UNMANAGED", "false") == "true",
			MaxOpenConns:           utils.EnvInt("DB_MAX_OPEN_CONNS"),
			MaxIdleConns:           utils.EnvInt("DB_MAX_IDLE_CONNS"),
			ConnMaxIdleTime:        utils.EnvInt("DB_CONN_MAX_IDLE_TIME"),
			ConnMaxLifetime:        utils.EnvInt("DB_CONN_MAX_LIFETIME"),
		}
	}

	a.config.DBConfig.SQLiteOnlyMainFile = a.config.DBConfig.SQLiteOnlyMainFile || a.config.PluginConfig.RestrictFiles
	a.config.DBConfig.Hooks = func() *db.Hooks {
		return a.config.Hooks.DBHooks
	}

	if a.config.DBConfig.Logger == nil {
		a.config.DBConfig.Logger = a.Logger()
	}

	if a.config.DBConfig.MigrationDir == "" {
		a.config.DBConfig.MigrationDir = a.migrationDir
	}

	if !utils.Contains(db.SupportDrivers, a.config.DBConfig.Driver) {
		return fmt.Errorf("unsupported database driver: %s", a.config.DBConfig.Driver)
	}

	if a.config.DBConfig.MigrationDir == "" {
		a.config.DBConfig.MigrationDir = a.migrationDir
	}

	// If driver is sqlite and the DB_NAME (file path) is not set,
	// Set the DB_NAME to the default sqlite db file path.
	if a.config.DBConfig.Driver == "sqlite" && a.config.DBConfig.Name == "" {
		a.config.DBConfig.Name = path.Join(a.dataDir, "fastschema.db")
		a.startupMessages = append(
			a.startupMessages,
			"Using default sqlite db file: "+a.config.DBConfig.Name,
		)
	}

	return nil
}

func (a *App) createDBClient() (err error) {
	if a.config.SchemaConfig.InDatabase() {
		ready := a.DB() != nil
		if err := a.startSchemaDatabase(); err != nil || ready {
			return err
		}
	} else {
		if client := a.DB(); client != nil {
			if err := a.checkClientFiles(client); err != nil {
				return err
			}
			return a.schemaStore.Migrated(context.Background(), client)
		}

		if err := a.prepareDBConfig(); err != nil {
			return err
		}

		if a.config.DB, err = entdbadapter.NewClient(a.config.DBConfig, a.schemaBuilder); err != nil {
			return a.explainStart(err)
		}

		if err := a.schemaStore.Migrated(context.Background(), a.config.DB); err != nil {
			return err
		}
	}

	if err := a.UpdateCache(context.Background()); err != nil {
		if a.config.DBConfig.MigrationMode != "manual" {
			return err
		}

		// The commands that create the tables need the app.
		a.migrationsNeeded = true
	}

	return nil
}

// explainStart names tables that are missing because of an earlier rename.
func (a *App) explainStart(err error) error {
	var failed *entdbadapter.CreateError
	store, ok := a.schemaStore.(*schemastore.Files)
	if !ok || !errors.As(err, &failed) {
		return err
	}
	client, e := connectForSchemas(a.config.DBConfig)
	if e != nil {
		return err
	}
	defer client.Close()

	return store.ExplainStart(context.Background(), client, failed.Names, err)
}

// checkClientFiles returns an error if the SQL of a plugin could use other files with a
// client that the app did not open itself.
func (a *App) checkClientFiles(client db.Client) error {
	if !a.config.PluginConfig.RestrictFiles || client.Dialect() != dialect.SQLite {
		return nil
	}
	if config := client.Config(); config != nil && config.SQLiteOnlyMainFile {
		return nil
	}

	return errors.New("the files of plugins are restricted (APP_PLUGIN_RESTRICT_FILES), " +
		"so the client in Config.DB must be created with SQLiteOnlyMainFile in its db.Config")
}

// finishInit does what init could not do before the migrations were applied. An
// app without roles must not serve requests.
func (a *App) finishInit() error {
	if err := a.finishSchemas(); err != nil {
		return err
	}

	if !a.migrationsNeeded {
		return nil
	}

	if err := a.UpdateCache(context.Background()); err != nil {
		return fmt.Errorf(`the database may need "fastschema migration up": %w`, err)
	}

	if err := a.createSetupPage(); err != nil {
		return err
	}

	a.migrationsNeeded = false
	return a.pluginsManager.Init()
}

func (a *App) createMailClients() (err error) {
	if a.config.MailConfig == nil {
		if err := a.readJSONEnv("MAIL", &a.config.MailConfig); err != nil {
			return err
		}
	}
	if a.config.MailConfig == nil {
		a.config.MailConfig = &fs.MailConfig{}
	}

	if a.config.MailConfig == nil || len(a.config.MailConfig.Clients) == 0 {
		return nil
	}

	// Ensure Templates struct exists and resolve from env vars
	if a.config.MailConfig.Templates == nil {
		a.config.MailConfig.Templates = &fs.EmailTemplates{}
	}
	if a.config.MailConfig.Templates.ActivationSubject == "" {
		a.config.MailConfig.Templates.ActivationSubject = utils.Env("MAIL_ACTIVATION_SUBJECT")
	}
	if a.config.MailConfig.Templates.ActivationBody == "" {
		a.config.MailConfig.Templates.ActivationBody = utils.Env("MAIL_ACTIVATION_BODY")
	}
	if a.config.MailConfig.Templates.RecoverySubject == "" {
		a.config.MailConfig.Templates.RecoverySubject = utils.Env("MAIL_RECOVERY_SUBJECT")
	}
	if a.config.MailConfig.Templates.RecoveryBody == "" {
		a.config.MailConfig.Templates.RecoveryBody = utils.Env("MAIL_RECOVERY_BODY")
	}

	if !utils.IsValidEmail(a.config.MailConfig.SenderMail) {
		return fmt.Errorf("invalid sender mail: %s", a.config.MailConfig.SenderMail)
	}

	if a.config.MailConfig.SenderName == "" {
		a.config.MailConfig.SenderName = a.config.AppName
	}

	defaultClientName := a.config.MailConfig.DefaultClientName
	if a.mailClients, err = mailer.NewMailersFromConfig(a.config.MailConfig); err != nil {
		return err
	}

	foundDefaultClient := false
	for _, client := range a.mailClients {
		if client.Name() == defaultClientName {
			a.defaultMailClient = client
			foundDefaultClient = true
			break
		}
	}

	if defaultClientName != "" && !foundDefaultClient {
		return fmt.Errorf("default mail client [%s] not found", defaultClientName)
	}

	if a.defaultMailClient == nil && len(a.mailClients) > 0 {
		a.defaultMailClient = a.mailClients[0]
	}

	return nil
}

func (a *App) getAppDir() {
	defer func() {
		a.startupMessages = append(a.startupMessages, "Using app directory: "+a.dir)
	}()

	if a.config.Dir == "" {
		a.dir = a.wd
		return
	}

	if filepath.IsAbs(a.config.Dir) || strings.HasPrefix(a.config.Dir, "/") {
		a.dir = a.config.Dir
		return
	}

	a.dir = path.Join(a.wd, a.config.Dir)
}

func (a *App) GetSetupToken(ctx context.Context) (string, error) {
	// If there is no roles and users, then the app is not setup
	// we need to setup the app.
	// Generate a random token and return it to enable the setup.
	// If there are roles or users, then the app is already setup.
	// Return an empty string to disable the setup.
	needSetup, err := a.needSetup(ctx)
	if err != nil {
		return "", err
	}

	if !needSetup {
		return "", nil
	}

	if a.setupToken == "" {
		a.setupToken = utils.RandomString(32)
	}

	return a.setupToken, nil
}

func (a *App) needSetup(ctx context.Context) (bool, error) {
	// If there is no roles and users, then the app is not setup
	// we need to setup the app.
	var err error
	var userCount int
	var roleCount int
	countOption := &db.QueryOption{
		Column: "id",
		Unique: true,
	}

	if userCount, err = db.Builder[*fs.User](a.DB()).Count(ctx, countOption); err != nil {
		return false, err
	}

	if roleCount, err = db.Builder[*fs.Role](a.DB()).Count(ctx, countOption); err != nil {
		return false, err
	}

	return userCount == 0 && roleCount == 0, nil
}

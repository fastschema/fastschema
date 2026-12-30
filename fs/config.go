package fs

import (
	"slices"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/logger"
)

type Config struct {
	Dir                    string                        `json:"dir"`
	AppName                string                        `json:"app_name"`
	AppKey                 string                        `json:"app_key"`
	BrandName              string                        `json:"brand_name"`        // White-label brand name shown in the dash; empty falls back to AppName
	BrandDescription       string                        `json:"brand_description"` // Tagline shown under the brand name
	BrandLogo              string                        `json:"brand_logo"`        // Logo as URL, data-URI, or inline SVG (sanitized client-side)
	BrandFavicon           string                        `json:"brand_favicon"`     // Favicon as URL, data-URI, or inline SVG (sanitized client-side)
	Port                   string                        `json:"port"`
	BaseURL                string                        `json:"base_url"`
	DashURL                string                        `json:"dash_url"`
	APIBaseName            string                        `json:"api_base_name"`
	DashBaseName           string                        `json:"dash_base_name"`
	Logger                 logger.Logger                 `json:"-"`
	LoggerConfig           *logger.Config                `json:"logger_config"` // If Logger is set, LoggerConfig will be ignored
	DB                     db.Client                     `json:"-"`
	DBConfig               *db.Config                    `json:"db_config"` // If DB is set, DBConfig will be ignored
	StorageConfig          *StorageConfig                `json:"storage_config"`
	AuthConfig             *AuthConfig                   `json:"auth_config"`
	MailConfig             *MailConfig                   `json:"mail_config"`
	RolePermissionSettings *RolePermissionSettingsConfig `json:"role_permission_settings"`
	AuditConfig            *AuditConfig                  `json:"audit_config"`
	SystemSchemas          []any                         `json:"-"` // types to build the system schemas
	Hooks                  *Hooks                        `json:"-"`
	HideResourcesInfo      bool                          `json:"hide_resources_info"`
	MaxRequestBodySize     int                           `json:"max_request_body_size"` // in bytes, default is 4MB
	TrustedProxies         []string                      `json:"trusted_proxies"`       // IP addresses or CIDR ranges of the reverse proxies in front of the app

	// WebSocketOrigins are the origins, such as https://app.example.com, whose pages
	// may open websockets with the cookie of a user. The host of the app and the
	// origins of BaseURL and DashURL are always allowed, "*" allows all. Websockets
	// with a token in a header or in the subprotocol do not depend on it.
	WebSocketOrigins []string `json:"websocket_origins"`
	// MaxWebSocketConnections is how many websockets can be open at once. The
	// default is 10000, a negative value turns the limit off.
	MaxWebSocketConnections int `json:"max_websocket_connections"`

	// CORSConfig decides which pages of other origins may use the API. The default
	// allows all origins, without cookies.
	CORSConfig *CORSConfig `json:"cors_config"`

	// ShutdownTimeout is how many seconds App.Shutdown waits for running requests.
	// The default is 10, a negative value waits without a limit.
	ShutdownTimeout int `json:"shutdown_timeout"`
	// DisableSignalHandling keeps App.Start from shutting down on SIGINT and SIGTERM.
	DisableSignalHandling bool `json:"disable_signal_handling"`

	// PluginTimeout is how many seconds a function of a plugin can run when a request
	// or a hook calls it. The time of its database queries counts. Config and Init of
	// a plugin have no limit, but the app waits at most a minute for an async Init.
	// The default is 0, which means no limit.
	PluginTimeout int `json:"plugin_timeout"`

	// PluginConfig is what plugins can use outside of the app.
	PluginConfig *PluginConfig `json:"plugin_config"`

	// OutboundConfig limits the requests to addresses that are not trusted.
	OutboundConfig *OutboundConfig `json:"outbound_config"`

	// WebhookConfig controls the webhooks, which are off by default.
	WebhookConfig *WebhookConfig `json:"webhook_config"`

	// MCPConfig controls the server for AI clients, which is off by default.
	MCPConfig *MCPConfig `json:"mcp_config"`

	// SchemaConfig decides where the schemas are stored, by default in files.
	SchemaConfig *SchemaConfig `json:"schema_config"`

	// BackupConfig controls the backups, which are off by default.
	BackupConfig *BackupConfig `json:"backup_config"`
	// ContentConfig has the limits for the versions of records.
	ContentConfig *ContentConfig `json:"content_config"`
}

func (ac *Config) Clone() *Config {
	c := &Config{
		Dir:                ac.Dir,
		AppName:            ac.AppName,
		AppKey:             ac.AppKey,
		BrandName:          ac.BrandName,
		BrandDescription:   ac.BrandDescription,
		BrandLogo:          ac.BrandLogo,
		BrandFavicon:       ac.BrandFavicon,
		Port:               ac.Port,
		BaseURL:            ac.BaseURL,
		DashURL:            ac.DashURL,
		APIBaseName:        ac.APIBaseName,
		DashBaseName:       ac.DashBaseName,
		Logger:             ac.Logger,
		DB:                 ac.DB,
		HideResourcesInfo:  ac.HideResourcesInfo,
		SystemSchemas:      append([]any{}, ac.SystemSchemas...),
		MaxRequestBodySize: ac.MaxRequestBodySize,
		TrustedProxies:     append([]string(nil), ac.TrustedProxies...),

		WebSocketOrigins:        append([]string(nil), ac.WebSocketOrigins...),
		MaxWebSocketConnections: ac.MaxWebSocketConnections,

		ShutdownTimeout:       ac.ShutdownTimeout,
		DisableSignalHandling: ac.DisableSignalHandling,
		PluginTimeout:         ac.PluginTimeout,
		PluginConfig:          ac.PluginConfig.Clone(),
		OutboundConfig:        ac.OutboundConfig.Clone(),
		WebhookConfig:         ac.WebhookConfig.Clone(),
		MCPConfig:             ac.MCPConfig.Clone(),
		SchemaConfig:          ac.SchemaConfig.Clone(),
		BackupConfig:          ac.BackupConfig.Clone(),
		ContentConfig:         ac.ContentConfig.Clone(),
	}

	if ac.DBConfig != nil {
		c.DBConfig = ac.DBConfig.Clone()
	}

	if ac.StorageConfig != nil {
		c.StorageConfig = ac.StorageConfig.Clone()
	}

	if ac.AuthConfig != nil {
		c.AuthConfig = ac.AuthConfig.Clone()
	}

	if ac.MailConfig != nil {
		c.MailConfig = ac.MailConfig.Clone()
	}

	if ac.LoggerConfig != nil {
		c.LoggerConfig = ac.LoggerConfig.Clone()
	}

	if ac.Hooks != nil {
		c.Hooks = ac.Hooks.Clone()
	}

	if ac.RolePermissionSettings != nil {
		c.RolePermissionSettings = ac.RolePermissionSettings.Clone()
	}

	if ac.CORSConfig != nil {
		c.CORSConfig = ac.CORSConfig.Clone()
	}

	if ac.AuditConfig != nil {
		c.AuditConfig = ac.AuditConfig.Clone()
	}

	return c
}

// CORSConfig decides which pages of other origins may use the API.
type CORSConfig struct {
	// AllowedOrigins are origins such as https://app.example.com. https://*.example.com
	// allows all subdomains, but not example.com itself. Empty or "*" allows all origins.
	AllowedOrigins []string `json:"allowed_origins"`
	// AllowCredentials lets the pages send the cookies of the user. It needs a list of
	// origins without "*".
	AllowCredentials bool     `json:"allow_credentials"`
	AllowedMethods   []string `json:"allowed_methods"` // Empty for the methods of the API
	AllowedHeaders   []string `json:"allowed_headers"` // Empty for the headers of the API
	MaxAge           int      `json:"max_age"`         // Seconds that a browser reuses the answer, 0 for its default
}

func (cc *CORSConfig) Clone() *CORSConfig {
	c := *cc
	c.AllowedOrigins = slices.Clone(cc.AllowedOrigins)
	c.AllowedMethods = slices.Clone(cc.AllowedMethods)
	c.AllowedHeaders = slices.Clone(cc.AllowedHeaders)

	return &c
}

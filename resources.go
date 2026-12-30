package fastschema

import (
	"net/http"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/hiddenschema"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/fastschema/fastschema/services"
	contentservice "github.com/fastschema/fastschema/services/content"
)

type AppConfig struct {
	Version   string           `json:"version"`
	Schemas   []*schema.Schema `json:"schemas"`
	Resources []*fs.Resource   `json:"resources"`
	// Webhooks tells a root user that webhooks are on.
	Webhooks bool `json:"webhooks,omitempty"`
	// Thumbnails has the sizes of the thumbnails that images have, by their names.
	Thumbnails map[string]*fs.ThumbnailSize `json:"thumbnails,omitempty"`
	// PluginJobs tells a root user that a plugin has a job.
	PluginJobs bool `json:"plugin_jobs,omitempty"`
	// MCP tells a root user that AI clients can connect.
	MCP bool `json:"mcp,omitempty"`
	// Backups tells a root user that the server makes backups.
	Backups bool `json:"backups,omitempty"`
}

// Brand is the public white-label payload served to guests so the login and
// setup screens can render the deployment's brand before authentication.
// It deliberately excludes schemas/resources/version to avoid leaking internals.
type Brand struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Logo        string `json:"logo"`
	Favicon     string `json:"favicon"`
}

func (a *App) createServices() {
	a.services = services.New(a)
	realTimeService := a.services.Realtime()

	a.config.Hooks.DBHooks.PostDBQuery = append(
		a.config.Hooks.DBHooks.PostDBQuery,
		a.services.File().FileListHook,
	)
	a.config.Hooks.DBHooks.PreDBCreate = append(
		a.config.Hooks.DBHooks.PreDBCreate,
		a.services.Role().CheckCreateHook,
	)
	a.config.Hooks.DBHooks.PostDBCreate = append(
		a.config.Hooks.DBHooks.PostDBCreate,
		a.services.Role().CacheCreateHook,
		realTimeService.ContentCreateHook,
	)
	a.config.Hooks.DBHooks.PreDBUpdate = append(
		a.config.Hooks.DBHooks.PreDBUpdate,
		a.services.Role().CheckUpdateHook,
		a.services.Auth().PasswordChangeHook,
	)
	a.config.Hooks.DBHooks.PostDBUpdate = append(
		a.config.Hooks.DBHooks.PostDBUpdate,
		a.services.Role().CacheUpdateHook,
		a.services.Auth().TokenUpdateHook,
		realTimeService.ContentUpdateHook,
	)
	a.config.Hooks.DBHooks.PreDBDelete = append(
		a.config.Hooks.DBHooks.PreDBDelete,
		realTimeService.ContentPreDeleteHook,
	)
	a.config.Hooks.DBHooks.PostDBDelete = append(
		a.config.Hooks.DBHooks.PostDBDelete,
		a.services.Role().CacheDeleteHook,
		a.services.Auth().TokenDeleteHook,
		realTimeService.ContentDeleteHook,
	)

	if a.config.StorageConfig.Thumbnails != nil {
		a.config.Hooks.DBHooks.PreDBCreate = append(a.config.Hooks.DBHooks.PreDBCreate, a.services.File().CheckCreateHook)
		a.config.Hooks.DBHooks.PreDBUpdate = append(a.config.Hooks.DBHooks.PreDBUpdate, a.services.File().CheckUpdateHook)
	}

	// Register audit-trail capture only when enabled; honor the configured
	// skip/redact lists.
	if audit := a.config.AuditConfig; audit.IsEnabled() {
		activityService := a.services.Activity()
		activityService.Configure(audit.SkipSchemas, audit.RedactFields)

		a.config.Hooks.DBHooks.PostDBCreate = append(
			a.config.Hooks.DBHooks.PostDBCreate,
			activityService.CaptureCreateHook,
		)
		a.config.Hooks.DBHooks.PostDBUpdate = append(
			a.config.Hooks.DBHooks.PostDBUpdate,
			activityService.CaptureUpdateHook,
		)
		a.config.Hooks.DBHooks.PostDBDelete = append(
			a.config.Hooks.DBHooks.PostDBDelete,
			activityService.CaptureDeleteHook,
		)
	}

	if a.config.WebhookConfig.IsEnabled() {
		a.services.Webhook().Configure(a.config.WebhookConfig, a.outboundClient)
		a.config.Hooks.DBHooks.Recorders = append(a.config.Hooks.DBHooks.Recorders, a.services.Webhook())
	}

	a.services.Version().Configure(a.config.ContentConfig, a.config.AuditConfig.RedactFields)
	a.config.Hooks.DBHooks.Preparers = append(a.config.Hooks.DBHooks.Preparers, a.services.Version())

	a.config.Hooks.PreResolve = append(
		a.config.Hooks.PreResolve,
		a.services.Auth().Authorize,
	)

	// Register the built-in registration policy as the first PreUserRegister hook
	// (chain entry [0]) so custom hooks added after New() see the normalized email.
	if ac := a.config.AuthConfig; ac != nil && ac.Registration != nil {
		a.config.Hooks.PreUserRegister = append(
			[]fs.PreUserRegisterHook{auth.BuiltinPolicyValidator(ac.Registration)},
			a.config.Hooks.PreUserRegister...,
		)
	}
}

func (a *App) createResources() {
	a.resources = fs.NewResourcesManager()
	if a.config.MCPConfig.IsEnabled() {
		a.configureMCP()
		// It answers requests without a key before anything else has to work.
		a.resources.Middlewares = append(a.resources.Middlewares, a.services.MCP().Guard)
	}
	a.resources.Middlewares = append(
		a.resources.Middlewares,
		a.services.Auth().ParseUser,
	)
	a.resources.Hooks = func() *fs.Hooks {
		return a.config.Hooks
	}

	a.api = a.resources.Group("api", &fs.Meta{Prefix: a.config.APIBaseName})
	a.services.Auth().CreateResource(a.api, a.authProviders)
	a.services.Auth().CreateAPIKeyResource(a.api)
	a.services.Schema().CreateResource(a.api)
	a.services.Content().CreateResource(a.api)
	a.services.Realtime().CreateResource(a.api)
	a.services.Role().CreateResource(a.api)
	a.services.File().CreateResource(a.api)
	a.services.Tool().CreateResource(a.api)
	a.services.Webhook().CreateResource(a.api)
	a.services.Job().CreateResource(a.api)
	a.services.Backup().CreateResource(a.api)
	if a.config.MCPConfig.IsEnabled() {
		a.services.MCP().CreateResource(a.api)
	}

	a.api.Add(fs.Get("config", func(c fs.Context, _ any) (*AppConfig, error) {
		schemas, err := a.services.Schema().List(c, nil)
		if err != nil {
			return nil, err
		}
		isRoot := c.User() != nil && c.User().IsRoot()
		return &AppConfig{
			Version:    Version,
			Schemas:    schemas,
			Resources:  a.ResourcesList(),
			Webhooks:   a.config.WebhookConfig.IsEnabled() && isRoot,
			PluginJobs: a.services.Job().HasJobs() && isRoot,
			Thumbnails: a.thumbnailSizes(),
			MCP:        a.config.MCPConfig.IsEnabled() && isRoot,
			Backups:    a.config.BackupConfig.IsEnabled() && isRoot,
		}, nil
	}))

	// Public brand endpoint: guests need it to render login/setup with the
	// deployment's brand. Brand data is static, so it is safe to cache.
	a.api.Add(fs.Get("config/brand", func(c fs.Context, _ any) (*Brand, error) {
		name := a.config.BrandName
		if name == "" {
			name = a.config.AppName
		}
		c.Header("Cache-Control", "public, max-age=3600")
		return &Brand{
			Name:        name,
			Description: a.config.BrandDescription,
			Logo:        a.config.BrandLogo,
			Favicon:     a.config.BrandFavicon,
		}, nil
	}, &fs.Meta{Public: true}))

	a.resources.Group("docs").
		Add(fs.NewResource("spec", func(c fs.Context, _ any) (any, error) {
			return a.CreateOpenAPISpec()
		}, &fs.Meta{Get: "/openapi.json"})).
		Add(fs.NewResource("viewer", func(c fs.Context, _ any) (any, error) {
			header := make(http.Header)
			header.Set("Content-Type", "text/html")

			return &fs.HTTPResponse{
				StatusCode: http.StatusOK,
				Header:     header,
				Body: []byte(utils.CreateSwaggerUIPage(
					a.config.BaseURL + "/docs/openapi.json",
				)),
			}, nil
		}, &fs.Meta{Get: "/"}))
}

func (a *App) ResourcesList() []*fs.Resource {
	schemas := a.DB().SchemaBuilder().Schemas()
	resources := a.resources.Clone()
	apiGroup := resources.Find("api")
	contentResource := apiGroup.Find("api.content")
	apiGroup.Remove("content")
	apiGroup.Remove("realtime")
	// This list is for the permissions of roles, and only root users can manage these.
	apiGroup.Remove("api-key")
	apiGroup.Remove("webhook")
	apiGroup.Remove("plugin-job")
	if a.config.BackupConfig.IsEnabled() {
		apiGroup.Remove("backup")
	}
	if a.config.MCPConfig.IsEnabled() {
		apiGroup.Remove("mcp") // It has the permissions of the content.
	}

	contentGroup := apiGroup.Group("content")
	realtimeContentGroup := apiGroup.Group("realtime").Group("content")
	for _, schema := range schemas {
		if hiddenschema.Is(schema.Name) {
			continue
		}

		schemaContentGroup := contentGroup.Group(schema.Name)
		for _, r := range contentResource.Resources() {
			if !contentservice.HasResource(schema, r.Name()) {
				continue
			}
			schemaContentGroup.AddResource(r.Name(), nil, r.Meta().Clone())
		}

		realtimeSchemaGroup := realtimeContentGroup.Group(schema.Name)
		realtimeSchemaGroup.AddResource("*", nil, &fs.Meta{})
		realtimeSchemaGroup.AddResource("create", nil, &fs.Meta{})
		realtimeSchemaGroup.AddResource("update", nil, &fs.Meta{})
		realtimeSchemaGroup.AddResource("delete", nil, &fs.Meta{})
	}

	return resources.Resources()
}

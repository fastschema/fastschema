package services

import (
	"errors"

	"github.com/fastschema/fastschema/fs"
	activityservice "github.com/fastschema/fastschema/services/activity"
	authservice "github.com/fastschema/fastschema/services/auth"
	backupservice "github.com/fastschema/fastschema/services/backup"
	contentservice "github.com/fastschema/fastschema/services/content"
	fileservice "github.com/fastschema/fastschema/services/file"
	jobservice "github.com/fastschema/fastschema/services/job"
	mcpservice "github.com/fastschema/fastschema/services/mcp"
	realtimeservice "github.com/fastschema/fastschema/services/realtime"
	roleservice "github.com/fastschema/fastschema/services/role"
	schemaservice "github.com/fastschema/fastschema/services/schema"
	toolservice "github.com/fastschema/fastschema/services/tool"
	versionservice "github.com/fastschema/fastschema/services/version"
	webhookservice "github.com/fastschema/fastschema/services/webhook"
)

type File = fileservice.FileService
type Role = roleservice.RoleService
type Schema = schemaservice.SchemaService
type Content = contentservice.ContentService
type Tool = toolservice.ToolService
type Auth = authservice.AuthService
type Realtime = realtimeservice.RealtimeService
type Activity = activityservice.ActivityService
type Webhook = webhookservice.WebhookService
type Job = jobservice.JobService
type MCP = mcpservice.MCPService
type Backup = backupservice.BackupService
type Version = versionservice.VersionService

type Services struct {
	file     *File
	role     *Role
	schema   *Schema
	content  *Content
	tool     *Tool
	auth     *Auth
	realtime *Realtime
	activity *Activity
	webhook  *Webhook
	job      *Job
	mcp      *MCP
	backup   *Backup
	version  *Version
}

type ServiceType interface {
	File | Role | Schema | Content | Tool | Auth | Realtime | Activity | Webhook | Job | MCP | Backup | Version
}

type ServicesProvider interface {
	Services() *Services
}

func Get[T ServiceType](app any) (*T, error) {
	appServices, ok := app.(ServicesProvider)
	if !ok {
		return nil, errors.New("app does not implement ServicesProvider")
	}

	var st *T
	var services = appServices.Services()

	switch any(st).(type) {
	case *authservice.AuthService:
		return any(services.Auth()).(*T), nil
	case *contentservice.ContentService:
		return any(services.Content()).(*T), nil
	case *fileservice.FileService:
		return any(services.File()).(*T), nil
	case *realtimeservice.RealtimeService:
		return any(services.Realtime()).(*T), nil
	case *roleservice.RoleService:
		return any(services.Role()).(*T), nil
	case *schemaservice.SchemaService:
		return any(services.Schema()).(*T), nil
	case *toolservice.ToolService:
		return any(services.Tool()).(*T), nil
	case *activityservice.ActivityService:
		return any(services.Activity()).(*T), nil
	case *webhookservice.WebhookService:
		return any(services.Webhook()).(*T), nil
	case *jobservice.JobService:
		return any(services.Job()).(*T), nil
	case *mcpservice.MCPService:
		return any(services.MCP()).(*T), nil
	case *backupservice.BackupService:
		return any(services.Backup()).(*T), nil
	case *versionservice.VersionService:
		return any(services.Version()).(*T), nil
	}

	return nil, errors.New("service not found")
}

func New(app fs.App) *Services {
	auth := authservice.New(app)
	version := versionservice.New(app)
	content := contentservice.New(app)
	content.UseVersions(version)
	schema := schemaservice.New(app)
	schema.UseVersions(version)

	return &Services{
		file:     fileservice.New(app),
		role:     roleservice.New(app),
		schema:   schema,
		content:  content,
		tool:     toolservice.New(app),
		auth:     auth,
		realtime: realtimeservice.New(app),
		activity: activityservice.New(app),
		webhook:  webhookservice.New(app),
		job:      jobservice.New(app),
		mcp:      mcpservice.New(app, auth),
		backup:   backupservice.New(app),
		version:  version,
	}
}

func (s *Services) File() *fileservice.FileService {
	return s.file
}

func (s *Services) Role() *roleservice.RoleService {
	return s.role
}

func (s *Services) Schema() *schemaservice.SchemaService {
	return s.schema
}

func (s *Services) Content() *contentservice.ContentService {
	return s.content
}

func (s *Services) Tool() *toolservice.ToolService {
	return s.tool
}

func (s *Services) Auth() *authservice.AuthService {
	return s.auth
}

func (s *Services) Realtime() *realtimeservice.RealtimeService {
	return s.realtime
}

func (s *Services) Activity() *activityservice.ActivityService {
	return s.activity
}

func (s *Services) Webhook() *webhookservice.WebhookService {
	return s.webhook
}

func (s *Services) Job() *jobservice.JobService {
	return s.job
}

func (s *Services) MCP() *mcpservice.MCPService {
	return s.mcp
}

func (s *Services) Backup() *backupservice.BackupService {
	return s.backup
}

func (s *Services) Version() *versionservice.VersionService {
	return s.version
}

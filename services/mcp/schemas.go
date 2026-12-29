package mcpservice

import (
	"net/http"
	"slices"
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
	contentservice "github.com/fastschema/fastschema/services/content"
	schemaservice "github.com/fastschema/fastschema/services/schema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxSchemas is how many schemas one answer has. An app can have hundreds.
const maxSchemas = 200

// recordTools are the tools for records, with the action of the content resource.
var recordTools = []struct{ tool, action string }{
	{toolList, "list"},
	{toolGet, "detail"},
	{toolCreate, "create"},
	{toolUpdate, "update"},
	{toolDelete, "delete"},
}

type schemaInfo struct {
	Name       string   `json:"name"`
	LabelField string   `json:"label_field,omitempty"` // names a record for people
	Tools      []string `json:"tools"`
	// Conditional are those of the tools that depend on a rule for each request.
	Conditional []string `json:"conditional,omitempty"`
}

func contentResource(schemaName, action string) string {
	return "api.content." + schemaName + "." + action
}

// mayUse reports whether a user can use an action with some records of a schema.
func (s *MCPService) mayUse(user *fs.User, schemaName, action string) (allowed, conditional bool) {
	if action != "list" && action != "detail" && contentservice.IsRootOnly(schemaName) && !user.IsRoot() {
		return false, false
	}

	return s.permissions.UserMayUse(user, contentResource(schemaName, action))
}

func (s *MCPService) schemaInfo(user *fs.User, sc *schema.Schema) *schemaInfo {
	info := &schemaInfo{Name: sc.Name, LabelField: sc.LabelFieldName, Tools: []string{}}
	for _, t := range recordTools {
		allowed, conditional := s.mayUse(user, sc.Name, t.action)
		if allowed {
			info.Tools = append(info.Tools, t.tool)
		}
		if conditional {
			info.Conditional = append(info.Conditional, t.tool)
		}
	}

	return info
}

// schemas returns the schemas that the content API of the dashboard lists.
func (s *MCPService) schemas() []*schema.Schema {
	return slices.DeleteFunc(s.app.SchemaBuilder().Schemas(), func(sc *schema.Schema) bool {
		return !schemaservice.IsListed(sc)
	})
}

// usableTools returns the tools that a user can use with one schema at least.
func (s *MCPService) usableTools(user *fs.User, tools []*mcp.Tool) []*mcp.Tool {
	usable, schemas := map[string]bool{}, s.schemas()
	for _, t := range recordTools {
		usable[t.tool] = slices.ContainsFunc(schemas, func(sc *schema.Schema) bool {
			allowed, _ := s.mayUse(user, sc.Name, t.action)
			return allowed
		})
		if usable[t.tool] {
			usable[toolSchemas], usable[toolDescribe] = true, true
		}
	}

	result := make([]*mcp.Tool, 0, len(tools))
	for _, tool := range tools {
		if usable[tool.Name] {
			result = append(result, tool)
		}
	}

	return result
}

func (s *MCPService) listSchemas(user *fs.User, search string) *mcp.CallToolResult {
	search = strings.ToLower(strings.TrimSpace(search))
	answer := struct {
		Total   int           `json:"total"`
		Schemas []*schemaInfo `json:"schemas"`
	}{Schemas: []*schemaInfo{}}
	for _, sc := range s.schemas() {
		if !strings.Contains(strings.ToLower(sc.Name), search) {
			continue
		}
		info := s.schemaInfo(user, sc)
		if len(info.Tools) == 0 {
			continue
		}
		if answer.Total++; answer.Total <= maxSchemas {
			answer.Schemas = append(answer.Schemas, info)
		}
	}

	return success(answer)
}

type fieldInfo struct {
	Name       string                  `json:"name"`
	Label      string                  `json:"label,omitempty"`
	Type       string                  `json:"type"`
	Multiple   bool                    `json:"multiple,omitempty"`
	Required   bool                    `json:"required,omitempty"`
	Unique     bool                    `json:"unique,omitempty"`
	Immutable  bool                    `json:"immutable,omitempty"`
	Size       int64                   `json:"size,omitempty"`
	Default    any                     `json:"default,omitempty"`
	Enums      []*schema.FieldEnum     `json:"enums,omitempty"`
	Validation *schema.FieldValidation `json:"validation,omitempty"`
	Relation   *relationInfo           `json:"relation,omitempty"`
}

type relationInfo struct {
	Type string `json:"type"`
	// Schema is empty if the key cannot read the related records.
	Schema string `json:"schema,omitempty"`
	Many   bool   `json:"many"`
}

func (s *MCPService) describeSchema(user *fs.User, name string) *mcp.CallToolResult {
	schemas := s.schemas()
	i := slices.IndexFunc(schemas, func(sc *schema.Schema) bool { return sc.Name == name })
	// The answer does not tell if a schema exists that the key cannot use.
	if i < 0 {
		return failure(http.StatusNotFound, "The schema does not exist, or the API key cannot use it")
	}
	info := s.schemaInfo(user, schemas[i])
	if len(info.Tools) == 0 {
		return failure(http.StatusNotFound, "The schema does not exist, or the API key cannot use it")
	}

	writes := slices.Contains(info.Tools, toolCreate) || slices.Contains(info.Tools, toolUpdate)
	answer := struct {
		*schemaInfo

		PrimaryField string       `json:"primary_field"`
		Fields       []*fieldInfo `json:"fields"`
	}{info, schemas[i].PrimaryKeyName(), []*fieldInfo{}}
	for _, f := range schemas[i].Fields {
		if isSecret(name, f.Name) {
			continue
		}
		field := &fieldInfo{
			Name: f.Name, Label: f.Label, Type: f.Type.String(), Multiple: f.IsMultiple, Unique: f.Unique,
			Immutable: f.Immutable, Size: f.Size, Enums: f.Enums, Validation: f.Validation,
		}
		if !f.IsSystemField {
			field.Required, field.Default = !f.Optional && f.Default == nil, f.Default
		}
		if f.Type.IsRelationType() && f.Relation != nil {
			readable := s.mayRead(user, f.Relation.TargetSchemaName)
			if !readable && !writes {
				continue
			}
			field.Relation = &relationInfo{
				Type: f.Relation.Type.String(),
				Many: f.Relation.Type.IsM2M() || (f.Relation.Type.IsO2M() && f.Relation.Owner),
			}
			if readable {
				field.Relation.Schema = f.Relation.TargetSchemaName
			}
		}
		answer.Fields = append(answer.Fields, field)
	}

	return success(answer)
}

func (s *MCPService) mayRead(user *fs.User, schemaName string) bool {
	list, _ := s.mayUse(user, schemaName, "list")
	detail, _ := s.mayUse(user, schemaName, "detail")

	return (list || detail) && schemaName != "session"
}

// isSecret reports whether a field is never available, although its schema is.
func isSecret(schemaName, field string) bool {
	return schemaName == "user" && field == "password"
}

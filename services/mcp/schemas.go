package mcpservice

import (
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
	info := &schemaInfo{Name: sc.Name, Tools: []string{}}
	for _, t := range recordTools {
		allowed, conditional := s.mayUse(user, sc.Name, t.action)
		if allowed {
			info.Tools = append(info.Tools, t.tool)
		}
		if conditional {
			info.Conditional = append(info.Conditional, t.tool)
		}
	}
	if f := sc.Field(sc.LabelFieldName); f != nil && info.knows(f) {
		info.LabelField = f.Name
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

package mcpservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/schema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultLimit = 10
	maxLimit     = 100

	// Every record of a list can have related records, and these again.
	maxRelatedRecords = 20
	maxSelectLevels   = 3
	maxSelect         = 100

	maxNameLength = 1024
)

// arguments are those of all tools. Every tool only knows some of them.
type arguments struct {
	Schema string          `json:"schema"`
	ID     json.RawMessage `json:"id"`
	Data   json.RawMessage `json:"data"`
	Filter json.RawMessage `json:"filter"`
	Sort   string          `json:"sort"`
	Select []string        `json:"select"`
	Page   *int            `json:"page"`
	Limit  *int            `json:"limit"`
	Count  *bool           `json:"count"`
	Search string          `json:"search"`
}

type runTool func(s *MCPService, ctx context.Context, args *arguments) *mcp.CallToolResult

func (s *MCPService) toolHandler(t *tool) mcp.ToolHandler {
	return func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, result := t.parse(request.Params.Arguments)
		if result != nil {
			return result, nil
		}

		return t.run(s, ctx, args), nil
	}
}

// parse reads the arguments. A misspelled one would otherwise change what a tool does, such
// as a list without its filter. The result is only set if they are invalid.
func (t *tool) parse(data json.RawMessage) (*arguments, *mcp.CallToolResult) {
	args := &arguments{}
	if data = bytes.TrimSpace(data); len(data) == 0 || bytes.Equal(data, []byte("null")) {
		data = []byte("{}")
	}

	names := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &names); err != nil {
		return nil, invalid("they must be an object")
	}
	for name, value := range names {
		if _, ok := t.properties[name]; !ok {
			return nil, invalid("%q is unknown", name)
		}
		if bytes.Equal(value, []byte("null")) {
			return nil, invalid("%q must not be null", name)
		}
	}
	for _, name := range t.required {
		if _, ok := names[name]; !ok {
			return nil, invalid("%q is required", name)
		}
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(args); err != nil {
		var typeError *json.UnmarshalTypeError
		if errors.As(err, &typeError) {
			return nil, invalid("%q must not be of the type %s", typeError.Field, typeError.Value)
		}
		return nil, invalid("they are not valid JSON")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, invalid("they are not valid JSON")
	}
	if _, ok := names["schema"]; ok && (args.Schema == "" || len(args.Schema) > maxNameLength) {
		return nil, invalid(`"schema" must be the name of a schema`)
	}

	return args, nil
}

func isObject(data json.RawMessage) bool {
	return bytes.HasPrefix(bytes.TrimSpace(data), []byte("{"))
}

func invalid(message string, args ...any) *mcp.CallToolResult {
	return failure(http.StatusBadRequest, "Invalid arguments: "+fmt.Sprintf(message, args...))
}

func tooLarge(name string) *mcp.CallToolResult {
	return invalid("%q must not be larger than %d bytes", name, maxQuerySize)
}

func runListSchemas(s *MCPService, ctx context.Context, args *arguments) *mcp.CallToolResult {
	return s.listSchemas(callOf(ctx).user, args.Search)
}

func runDescribeSchema(s *MCPService, ctx context.Context, args *arguments) *mcp.CallToolResult {
	return s.describeSchema(callOf(ctx).user, args.Schema)
}

func (s *MCPService) contentPath(schemaName string) string {
	return s.options.APIPath + "/content/" + url.PathEscape(schemaName)
}

func runList(s *MCPService, ctx context.Context, args *arguments) *mcp.CallToolResult {
	page, limit := 1, defaultLimit
	if args.Page != nil {
		page = *args.Page
	}
	if args.Limit != nil {
		limit = *args.Limit
	}
	if page < 1 {
		return invalid(`"page" must be 1 or more`)
	}
	if limit < 1 || limit > maxLimit {
		return invalid(`"limit" must be between 1 and %d`, maxLimit)
	}

	if len(args.Filter) > maxQuerySize {
		return tooLarge("filter")
	}
	if len(args.Sort) > maxQuerySize {
		return tooLarge("sort")
	}

	query, result := s.selectQuery(args)
	if result != nil {
		return result
	}
	query.Set("page", strconv.Itoa(page))
	query.Set("limit", strconv.Itoa(limit))
	if args.Filter != nil {
		if !isObject(args.Filter) {
			return invalid(`"filter" must be an object`)
		}
		query.Set("filter", string(args.Filter))
	}
	if args.Sort != "" {
		query.Set("sort", args.Sort)
	}
	if args.Count != nil {
		query.Set("count", strconv.FormatBool(*args.Count))
	}

	data, result := s.forward(ctx, restfulresolver.ForwardRequest{
		ResourceID: "api.content.list", Method: http.MethodGet, Path: s.contentPath(args.Schema), Query: query,
	})
	if result != nil {
		return result
	}

	return success(data)
}

func runGet(s *MCPService, ctx context.Context, args *arguments) *mcp.CallToolResult {
	query, result := s.selectQuery(args)
	if result != nil {
		return result
	}

	return s.recordRequest(ctx, args, restfulresolver.ForwardRequest{
		ResourceID: "api.content.detail", Method: http.MethodGet, Query: query,
	})
}

func runCreate(s *MCPService, ctx context.Context, args *arguments) *mcp.CallToolResult {
	return s.recordRequest(ctx, args, restfulresolver.ForwardRequest{
		ResourceID: "api.content.create", Method: http.MethodPost, Body: args.Data,
	})
}

func runUpdate(s *MCPService, ctx context.Context, args *arguments) *mcp.CallToolResult {
	return s.recordRequest(ctx, args, restfulresolver.ForwardRequest{
		ResourceID: "api.content.update", Method: http.MethodPut, Body: args.Data,
	})
}

func runDelete(s *MCPService, ctx context.Context, args *arguments) *mcp.CallToolResult {
	return s.recordRequest(ctx, args, restfulresolver.ForwardRequest{
		ResourceID: "api.content.delete", Method: http.MethodDelete,
	})
}

// recordRequest sends a request for one record.
func (s *MCPService) recordRequest(
	ctx context.Context,
	args *arguments,
	r restfulresolver.ForwardRequest,
) *mcp.CallToolResult {
	r.Path = s.contentPath(args.Schema)
	if args.ID != nil {
		id, ok := recordID(args.ID)
		if !ok {
			return invalid(`"id" must be a text or an integer`)
		}
		r.Path += "/" + url.PathEscape(id)
	}
	if args.Data != nil {
		if !isObject(args.Data) {
			return invalid(`"data" must be an object`)
		}
		if args.Schema == "user" && hasKey(args.Data, "password") {
			return failure(http.StatusForbidden, "The password of a user cannot be set with this tool")
		}
	}

	data, result := s.forward(ctx, r)
	if result != nil {
		return result
	}

	result = success(map[string]json.RawMessage{"record": data})
	if result.IsError && r.Method != http.MethodGet {
		return success(map[string]string{"message": "The change is stored, but the record is too large to return"})
	}

	return result
}

// recordID returns the part of the path for the ID of a record.
func recordID(data json.RawMessage) (string, bool) {
	var id string
	if json.Unmarshal(data, &id) == nil {
		return id, id != "" && len(id) <= maxNameLength
	}

	id = string(data)
	digits := strings.TrimPrefix(id, "-")
	isInteger := digits != "" && strings.Trim(digits, "0123456789") == ""

	return id, isInteger && len(id) <= maxNameLength
}

// hasKey reports whether a JSON value has an object with the key at any level. It reads the
// tokens, because a decoded object only has the last one of equal keys.
func hasKey(data json.RawMessage, key string) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	inObject, isKey := []bool{}, false
	for {
		token, err := decoder.Token()
		if err != nil {
			return false
		}

		switch token := token.(type) {
		case json.Delim:
			if token == '{' || token == '[' {
				inObject = append(inObject, token == '{')
				isKey = token == '{'
				continue
			}
			inObject = inObject[:len(inObject)-1]
		case string:
			if isKey {
				if token == key {
					return true
				}
				isKey = false
				continue
			}
		}
		// A value has ended, so an object goes on with a key.
		isKey = len(inObject) > 0 && inObject[len(inObject)-1]
	}
}

// selectQuery returns the query for the selected fields. It limits the related records,
// because the REST API returns all of them.
func (s *MCPService) selectQuery(args *arguments) (url.Values, *mcp.CallToolResult) {
	query := url.Values{}
	if len(args.Select) == 0 {
		return query, nil
	}
	selected := strings.Join(args.Select, ",")
	if strings.Count(selected, ",") >= maxSelect {
		return nil, invalid(`"select" must not have more than %d fields`, maxSelect)
	}

	options := map[string]map[string]int{}
	builder := s.app.SchemaBuilder()
	for field := range strings.SplitSeq(selected, ",") {
		if field == "" {
			return nil, invalid(`"select" must not have an empty field`)
		}
		if strings.Count(field, ".") >= maxSelectLevels {
			return nil, invalid("a selected field must not have more than %d levels", maxSelectLevels)
		}
		for _, path := range relationPaths(builder, args.Schema, field) {
			options[path] = map[string]int{"limit": maxRelatedRecords}
		}
	}
	query.Set("select", selected)
	if len(options) > 0 {
		query.Set("select_options", string(encode(options)))
	}

	return query, nil
}

// relationPaths returns the relations in the path of a field: "author" and
// "author.country" for "author.country.name".
func relationPaths(builder *schema.Builder, schemaName, path string) []string {
	paths, names := []string{}, strings.Split(path, ".")
	for i, name := range names {
		sc, err := builder.Schema(schemaName)
		if err != nil {
			break
		}
		field := sc.Field(name)
		if field == nil || !field.Type.IsRelationType() || field.Relation == nil {
			break
		}
		paths = append(paths, strings.Join(names[:i+1], "."))
		schemaName = field.Relation.TargetSchemaName
	}

	return paths
}

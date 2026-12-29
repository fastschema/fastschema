package mcpservice

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime/debug"

	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// success returns data in both forms that the protocol has, because old clients only read
// the text.
func success(data any) *mcp.CallToolResult {
	text, err := json.Marshal(data)
	if err != nil {
		return failure(http.StatusInternalServerError, "Internal Server Error")
	}
	if len(text) > maxAnswerSize {
		return failure(http.StatusRequestEntityTooLarge, fmt.Sprintf(
			"The answer has %d bytes, but the limit is %d. Select fewer fields or use a smaller limit", len(text), maxAnswerSize,
		))
	}

	return &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: string(text)}},
		StructuredContent: json.RawMessage(text),
	}
}

// failure is an error that the client shows to its model, which can correct the call.
func failure(status int, message string) *mcp.CallToolResult {
	return failed(status, encode(&errors.Error{Message: message}))
}

// failed returns an error of the REST API as it is.
func failed(status int, err json.RawMessage) *mcp.CallToolResult {
	text := encode(map[string]any{"status": status, "error": err})
	if len(text) > maxAnswerSize {
		return failure(status, http.StatusText(status))
	}

	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(text)}}, IsError: true}
}

// forward sends the request of a tool to a resource. The result has the data of the answer,
// or it is nil and the call has failed.
func (s *MCPService) forward(ctx context.Context, r restfulresolver.ForwardRequest) (json.RawMessage, *mcp.CallToolResult) {
	ctx, cancel := context.WithTimeout(ctx, s.options.Timeout)
	defer cancel()
	response := callOf(ctx).forwarder.Do(ctx, r)
	// A resource can answer any error if its context has ended.
	if response.Status >= http.StatusBadRequest && ctx.Err() != nil {
		return nil, failure(http.StatusGatewayTimeout, fmt.Sprintf(
			"The call took longer than %s. Check if a change is stored before you repeat it", s.options.Timeout,
		))
	}

	answer := struct {
		Error json.RawMessage `json:"error"`
		Data  json.RawMessage `json:"data"`
	}{}
	err := json.Unmarshal(response.Body, &answer)
	switch {
	case response.Status >= http.StatusBadRequest && err == nil && len(answer.Error) > 0:
		return nil, failed(response.Status, answer.Error)
	case response.Status >= http.StatusBadRequest:
		return nil, failure(response.Status, http.StatusText(response.Status))
	case err != nil || len(answer.Data) == 0: // A hook of the app can answer anything.
		return json.RawMessage("null"), nil
	}

	return answer.Data, nil
}

// encode is for values that always have a JSON form.
func encode(value any) []byte {
	text, err := json.Marshal(value)
	if err != nil {
		return []byte("null")
	}

	return text
}

func logPanic(ctx context.Context, reason any) {
	if c := callOf(ctx); c != nil {
		c.logger.Error(fmt.Sprintf("%v %s\n", reason, debug.Stack()), logger.LogContext{"recovered": true})
	}
}

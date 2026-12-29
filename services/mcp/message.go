package mcpservice

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// readMessage returns the message of a request, or the answer to one that the SDK must not
// get.
func readMessage(c *restfulresolver.Context) ([]byte, *fs.HTTPResponse) {
	// The body stays as it was sent, so its size is known before the server reads it.
	request := &c.Context().Request
	for _, header := range request.Header.PeekAll("Content-Encoding") {
		for encoding := range strings.SplitSeq(string(header), ",") {
			encoding = strings.TrimSpace(encoding)
			if encoding != "" && !strings.EqualFold(encoding, "identity") {
				return nil, refuse(http.StatusUnsupportedMediaType, "Compressed requests are not supported")
			}
		}
	}

	body := request.Body()
	switch text := bytes.TrimLeft(body, " \t\r\n"); {
	case len(body) > maxRequestSize:
		return nil, refuse(http.StatusRequestEntityTooLarge, fmt.Sprintf("The request is larger than %d bytes", maxRequestSize))
	case bytes.HasPrefix(text, []byte("[")):
		return nil, refuse(http.StatusBadRequest, "Batches are not supported")
	case restfulresolver.JSONDepthExceeds(body, maxDepth):
		return nil, refuse(http.StatusBadRequest, fmt.Sprintf("The request has more than %d levels", maxDepth))
	}

	// The names are those that the SDK reads: it does not ignore their case, and the last one
	// of equal names counts.
	message := map[string]json.RawMessage{}
	if err := json.Unmarshal(body, &message); err != nil {
		return nil, refuse(http.StatusBadRequest, "The request is not a JSON object")
	}
	if id, ok := message["id"]; ok && !isRequestID(id) {
		return nil, refuse(http.StatusBadRequest, "The ID of a request must be a text or an integer with 64 bits")
	}

	return body, nil
}

// isRequestID reports whether the answer can have the same ID. The SDK would round other
// numbers, and the client could not find its request.
func isRequestID(id json.RawMessage) bool {
	if bytes.HasPrefix(id, []byte(`"`)) {
		var text string
		return json.Unmarshal(id, &text) == nil && !strings.ContainsRune(text, utf8.RuneError)
	}
	number, err := strconv.ParseInt(string(id), 10, 64)

	return err == nil && strconv.FormatInt(number, 10) == string(id)
}

// refuse is the answer to a message that the server does not read. It has no ID, because the
// ID is not known.
func refuse(status int, message string) *fs.HTTPResponse {
	body := encode(map[string]any{
		"jsonrpc": "2.0", "error": map[string]any{"code": jsonrpc.CodeInvalidRequest, "message": message},
	})

	return &fs.HTTPResponse{
		StatusCode: status, Body: body, Header: http.Header{"Content-Type": []string{"application/json"}},
	}
}

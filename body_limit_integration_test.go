package fastschema_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
)

// The limit of a request body is also the limit of its decompressed data.
func TestCompressedBodyLimit(t *testing.T) {
	const limit = 64 * 1024
	clearEnvs(t)
	t.Setenv("MCP_ENABLED", "true")
	app, err := fastschema.New(&fs.Config{
		Dir: tempDir(t), HideResourcesInfo: true, MaxRequestBodySize: limit, Logger: logger.CreateMockLogger(true),
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, app.Shutdown()) })
	handler, err := app.HTTPAdaptor()
	require.NoError(t, err)

	token := ""
	sendEncoded := func(method, path, contentType, encoding string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		if encoding != "" {
			req.Header.Set("Content-Encoding", encoding)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp := httptest.NewRecorder()
		handler(resp, req)
		return resp
	}
	send := func(method, path, contentType string, body []byte) *httptest.ResponseRecorder {
		return sendEncoded(method, path, contentType, "gzip", fasthttp.AppendGzipBytes(nil, body))
	}

	const contentType = "application/json"
	setup := fmt.Sprintf(`{"token": %q, "username": "admin", "email": "admin@site.local", "password": "secret123"}`,
		utils.Must(app.GetSetupToken(context.Background())))
	resp := send(http.MethodPost, "/api/setup", contentType, []byte(setup))
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	resp = sendEncoded(http.MethodPost, "/api/auth/local/login", contentType, "", []byte(`{"login": "admin", "password": "secret123"}`))
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var login struct{ Data struct{ Token string } }
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &login))

	form := &bytes.Buffer{}
	writer := multipart.NewWriter(form)
	_, err = utils.Must(writer.CreateFormFile("file", "a.txt")).Write(bytes.Repeat([]byte("a"), 2*limit))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	large := []byte(`{"name": "` + strings.Repeat("a", 2*limit) + `"}`)
	resp = sendEncoded(http.MethodPost, "/api/mcp", contentType, "", large)
	assert.Equal(t, http.StatusRequestEntityTooLarge, resp.Code, "MCP has its own limit, but not a larger one than the app")

	id := uuid.NewString()
	for _, tt := range []struct {
		method, path, contentType string
		body                      []byte
		public                    bool
	}{
		{http.MethodPost, "/api/auth/local/login", contentType, large, true},
		{http.MethodPost, "/api/content/role", contentType, large, false},
		{http.MethodPut, "/api/content/role/" + id, contentType, large, false},
		{http.MethodPut, "/api/content/role/update", contentType, large, false},
		{http.MethodPost, "/api/role", contentType, large, false},
		{http.MethodPut, "/api/role/" + id, contentType, large, false},
		{http.MethodPost, "/api/schema", contentType, large, false},
		{http.MethodPost, "/api/schema/import", writer.FormDataContentType(), form.Bytes(), false},
		{http.MethodPost, "/api/file/upload", writer.FormDataContentType(), form.Bytes(), false},
		{http.MethodPost, "/api/api-key", contentType, large, false},
		{http.MethodPost, "/api/webhook", contentType, large, false},
		{http.MethodPut, "/api/webhook/" + id, contentType, large, false},
		{http.MethodPost, "/api/auth/token/refresh", contentType, large, true},
		{http.MethodPost, "/api/auth/logout", contentType, large, false},
	} {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			token = utils.If(tt.public, "", login.Data.Token)
			resp := send(tt.method, tt.path, tt.contentType, tt.body)
			assert.Equal(t, http.StatusRequestEntityTooLarge, resp.Code, resp.Body.String())
			resp = sendEncoded(tt.method, tt.path, tt.contentType, "", tt.body)
			assert.Equal(t, http.StatusRequestEntityTooLarge, resp.Code, resp.Body.String())
			resp = sendEncoded(tt.method, tt.path, tt.contentType, "gzip, other", []byte("{}"))
			assert.Equal(t, http.StatusUnsupportedMediaType, resp.Code, resp.Body.String())
		})
	}
}

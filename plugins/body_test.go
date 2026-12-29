package plugins_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
)

const pluginBodies = `
const payload = (ctx) => ctx.Payload().Get('name').length;
const payloadAsync = async (ctx) => payload(ctx);
const body = (ctx) => ctx.Body() && 1;
const none = () => 1;
const files = (ctx) => ctx.Files().length;
const handled = (ctx) => {
	try {
		return payload(ctx);
	} catch (e) {
		return e.message;
	}
};
const other = (ctx) => {
	handled(ctx);
	throw new Error('something else');
};
const checkBody = (ctx) => {
	if (ctx.Arg('check') === '1') payload(ctx);
};
const checkBodyAsync = async (ctx) => {
	if (ctx.Arg('check') === 'async') payload(ctx);
};

const Config = (config) => {
	config.OnPreResolve(checkBody);
	config.OnPreResolve(checkBodyAsync);
};
const Init = (plugin) => {
	const group = plugin.resources.Find('api').Group('plugin');
	for (const [name, resource] of Object.entries({ payload, payloadAsync, body, none, files, handled, other })) {
		group.Add(resource, { post: '/' + name, public: true });
	}
};

export default { Config, Init, payload, payloadAsync, body, none, files, handled, other, checkBody, checkBodyAsync };
`

// A script can not catch the status of an error and throw it again, but the client needs it.
func TestPluginRefusedBody(t *testing.T) {
	for _, restrict := range []bool{false, true} {
		t.Run(fmt.Sprint("restrict files ", restrict), func(t *testing.T) { testRefusedBody(t, restrict) })
	}
}

func testRefusedBody(t *testing.T, restrict bool) {
	const limit = 64 * 1024
	app, plugin := newAccessPlugin(t, &fs.Config{PluginConfig: &fs.PluginConfig{RestrictFiles: restrict}}, pluginBodies)
	require.NoError(t, plugin.Config())
	require.NoError(t, plugin.Init())
	require.NoError(t, app.Resources().Init())
	app.Resources().Hooks = app.Hooks
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: app.Resources(), MaxRequestBodySize: limit, Logger: logger.CreateMockLogger(true),
	}).Server()

	json := func(size int) []byte {
		return fasthttp.AppendGzipBytes(nil, []byte(`{"name": "`+strings.Repeat("a", size)+`"}`))
	}
	const (
		tooLarge = "The request body has more than 65536 bytes"
		unknown  = "The request body has an unsupported encoding"
	)
	// Body is not documented, so a plugin with restricted files does not have it.
	bodyStatus, bodyAnswer := 413, tooLarge
	if restrict {
		bodyStatus, bodyAnswer = 500, "not a function"
	}
	for _, tt := range []struct {
		path, encoding string
		body           []byte
		status         int
		answer         string
	}{
		{"payload", "gzip", json(10), 200, `{"data":10}`},
		{"payload", "gzip", json(limit), 413, tooLarge},
		{"payload", "gzip, other", json(10), 415, unknown},
		{"payload", "gzip", []byte("x"), 400, "can not be decompressed"},
		{"payloadAsync", "gzip", json(limit), 413, tooLarge},
		{"payloadAsync", "gzip, other", json(10), 415, unknown},
		{"files", "gzip", json(limit), 413, tooLarge},
		{"files", "gzip, other", json(10), 415, unknown},
		{"handled", "gzip", json(limit), 200, tooLarge},
		{"other", "gzip", json(limit), 500, "something else"},
		{"none?check=1", "gzip", json(limit), 413, tooLarge},
		{"none?check=1", "gzip, other", json(10), 415, unknown},
		{"none?check=async", "gzip", json(limit), 413, tooLarge},
		{"none?check=async", "gzip, other", json(10), 415, unknown},
		{"body", "gzip", json(limit), bodyStatus, bodyAnswer},
	} {
		t.Run(tt.path+" "+tt.encoding, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/plugin/"+tt.path, bytes.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Content-Encoding", tt.encoding)
			resp := utils.Must(server.Test(req))
			answer := utils.Must(utils.ReadCloserToString(resp.Body))
			assert.Equal(t, tt.status, resp.StatusCode, answer)
			assert.Contains(t, answer, tt.answer)
			if tt.status < http.StatusInternalServerError {
				assert.NotContains(t, answer, "plugin.js", "the answer must not have the stack of the script")
			}
		})
	}
}

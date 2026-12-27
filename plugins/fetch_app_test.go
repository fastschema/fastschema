package plugins_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const ordersPlugin = `
const request = (path, key) => fetch(BASE + path + '?token=hidden-query', { headers: { Authorization: 'Bearer ' + key } });

const order = async c => {
	const res = await request('/orders/' + c.Arg('id'), $secret('PLUGIN_TEST_KEY'));
	return { id: c.Arg('id'), text: await res.text() };
};
const failure = async () => { await request('/slow', $secret('PLUGIN_TEST_KEY')); };

// A hook that also runs in transactions.
const PreDBCreate = async (c, schema, data) => {
	if (schema.name !== 'role') return;
	const res = await request('/check/' + data.Get('name'), $secret('PLUGIN_TEST_KEY'));
	if (!res.ok) throw new Error('refused by the API');
};

const Config = config => config.OnPreDBCreate(PreDBCreate);
const Init = plugin => plugin.resources.Find('api').Group('orders').
	Add(order, { get: '/order', public: true }).
	Add(failure, { get: '/failure', public: true });
export default { Config, Init, order, failure, PreDBCreate };
`

func newOrdersApp(t testing.TB) (db.Client, http.HandlerFunc, *logger.MockLogger) {
	log := logger.CreateMockLogger(true)
	t.Setenv("PLUGIN_TEST_KEY", "hidden-value")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer hidden-value" || strings.HasSuffix(r.URL.Path, "/refused") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Path == "/slow" {
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		}
		_, _ = io.WriteString(w, r.URL.Path)
	}))
	t.Cleanup(server.Close)

	app, plugin := newAccessPlugin(t, &fs.Config{
		Logger:       log,
		PluginConfig: &fs.PluginConfig{FetchHosts: []string{"*"}, Secrets: []string{"PLUGIN_TEST_KEY"}, FetchTimeout: 1},
	}, strings.ReplaceAll(ordersPlugin, "BASE", "'"+server.URL+"'"))
	require.NoError(t, plugin.Config())
	require.NoError(t, plugin.Init())
	require.NoError(t, app.Resources().Init())
	handler, err := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: app.Resources(), Logger: log,
	}).HTTPAdaptor()
	require.NoError(t, err)

	return app.DB(), handler, log
}

func TestFetchInRequests(t *testing.T) {
	_, handler, log := newOrdersApp(t)
	var wg sync.WaitGroup
	for worker := range 6 {
		wg.Go(func() {
			for i := range 5 {
				id := strings.Repeat("x", worker*5+i+1)
				recorder := httptest.NewRecorder()
				handler(recorder, httptest.NewRequest("GET", "/api/orders/order?id="+id, nil))
				assert.JSONEq(t, `{"data":{"id":"`+id+`","text":"/orders/`+id+`"}}`, recorder.Body.String())
			}
		})
	}
	wg.Wait()

	recorder := httptest.NewRecorder()
	handler(recorder, httptest.NewRequest("GET", "/api/orders/failure", nil))
	assert.Equal(t, 500, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "the time limit was exceeded")
	assert.NotContains(t, recorder.Body.String(), "hidden")
	assertLogHidesValues(t, log)
}

// assertLogHidesValues checks that neither the secret nor the query was logged.
func assertLogHidesValues(t *testing.T, log *logger.MockLogger) {
	require.NotEmpty(t, log.Messages)
	for _, message := range log.Messages {
		assert.NotContains(t, message.String(), "hidden")
	}
}

func TestFetchInTransaction(t *testing.T) {
	client, _, log := newOrdersApp(t)
	create := func(names ...string) error {
		return db.WithTx(client, t.Context(), func(tx db.Client) error {
			for _, name := range names {
				if _, err := db.Create[*entity.Entity](t.Context(), tx, map[string]any{"name": name}, "role"); err != nil {
					return err
				}
			}
			return nil
		})
	}

	require.ErrorContains(t, create("first", "refused"), "refused by the API")
	require.NoError(t, create("second", "third"))
	roles, err := db.Builder[*entity.Entity](client, "role").Get(t.Context())
	require.NoError(t, err)
	names := []string{}
	for _, role := range roles {
		names = append(names, role.GetString("name"))
	}
	assert.Equal(t, []string{"second", "third"}, names)
	for _, message := range log.Messages {
		assert.NotContains(t, message.String(), "hidden")
	}
}

// The memory must not depend on the number of requests, also with only one call.
func TestFetchMemory(t *testing.T) {
	data := bytes.Repeat([]byte{0, 1, 2, 255}, 4<<10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) }))
	defer server.Close()
	plugin := fetchPlugin(t, &fs.Config{}, `
		for (let i = 0; i < context; i++) {
			const res = await fetch(base, { method: 'POST', body: new Uint8Array(1000) });
			if ((await res.arrayBuffer()).byteLength !== 16384) throw new Error('wrong size');
		}
	`)
	measure := func(calls, requests int) uint64 {
		for range calls {
			_, err := plugin.InvokeJsFunc("run", server.URL, requests)
			require.NoError(t, err)
		}
		runtime.GC()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)

		return stats.HeapAlloc
	}

	// A runtime is replaced after 200 calls, so these numbers end at the same point.
	for name, run := range map[string][4]int{"many calls": {200, 1, 400, 1}, "one call": {1, 100, 1, 300}} {
		before := measure(run[0], run[1])
		after := measure(run[2], run[3])
		t.Logf("%s: heap: %d KB, then %d KB", name, before/1024, after/1024)
		assert.Less(t, after, before+8<<20, name)
	}
}

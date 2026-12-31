package plugins_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/plugins"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fetchPlugin runs the code in the async function "run" of a plugin. The code can use
// base, the URL of the server.
func fetchPlugin(t testing.TB, config *fs.Config, code string) *plugins.Plugin {
	if config.PluginConfig == nil {
		config.PluginConfig = &fs.PluginConfig{FetchHosts: []string{"*"}}
	}
	_, plugin := newAccessPlugin(t, config, `
		const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
		const run = async (base, context) => { `+code+` };
		const count = () => { globalThis.calls = (globalThis.calls ?? 0) + 1; return globalThis.calls; };
		export default { run, count };
	`)
	return plugin
}

func runFetch(t testing.TB, config *fs.Config, handler http.HandlerFunc, code string) (any, error) {
	server := httptest.NewServer(handler)
	defer server.Close()
	return fetchPlugin(t, config, code).InvokeJsFunc("run", server.URL)
}

func echoHandler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	w.Header().Add("X-List", "a")
	w.Header().Add("X-List", "b")
	w.Header().Add("Set-Cookie", "a=1")
	w.Header().Add("Set-Cookie", "b=2")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"method": r.Method, "path": r.URL.Path, "query": r.URL.RawQuery, "headers": r.Header, "body": string(body),
	})
}

func TestFetch(t *testing.T) {
	result, err := runFetch(t, &fs.Config{}, echoHandler, `
		const res = await fetch(base + '/items?a=1#hash', {
			method: 'post',
			headers: { Authorization: 'Bearer key', 'X-Number': 5 },
			body: JSON.stringify({ name: 'Xin chào' }),
		});
		const names = [];
		res.headers.forEach((value, name) => names.push(name));
		return {
			ok: res.ok, status: res.status, statusText: res.statusText, url: res.url.replace(base, ''), redirected: res.redirected,
			list: res.headers.get('x-list'), has: [res.headers.has('X-LIST'), res.headers.has('x-none')], none: res.headers.get('x-none'),
			cookies: res.headers.getSetCookie(), entries: [...res.headers.entries()].length === names.length, sorted: names.join() === names.toSorted().join(),
			iterable: Object.fromEntries(res.headers)['x-list'],
			sent: await res.json(), again: (await res.text()).length > 0,
		};
	`)
	require.NoError(t, err)
	value := result.(map[string]any)
	sent := value["sent"].(map[string]any)
	delete(value, "sent")
	assert.Equal(t, map[string]any{
		"ok": true, "status": int64(201), "statusText": "Created", "url": "/items?a=1", "redirected": false,
		"list": "a, b", "has": []any{true, false}, "none": nil, "cookies": []any{"a=1", "b=2"}, "entries": true, "sorted": true,
		"iterable": "a, b", "again": true,
	}, normalize(value))
	assert.Equal(t, "POST", sent["method"])
	assert.Equal(t, "a=1", sent["query"])
	assert.JSONEq(t, `{"name":"Xin chào"}`, sent["body"].(string))
	headers := sent["headers"].(map[string]any)
	assert.Equal(t, []any{"Bearer key"}, headers["Authorization"])
	assert.Equal(t, []any{"5"}, headers["X-Number"])
	assert.Equal(t, []any{"text/plain;charset=UTF-8"}, headers["Content-Type"])
	assert.Equal(t, []any{"FastSchema"}, headers["User-Agent"])
}

// normalize gives numbers one type.
func normalize(value map[string]any) map[string]any {
	for name, item := range value {
		switch item := item.(type) {
		case int:
			value[name] = int64(item)
		case float64:
			value[name] = int64(item)
		}
	}
	return value
}

func TestFetchBinary(t *testing.T) {
	result, err := runFetch(t, &fs.Config{}, func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Content-Type"))
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write(body)
	}, `
		const sent = Uint8Array.from({ length: 1024 }, (_, i) => i % 256);
		const same = async body => {
			const res = await fetch(base, { method: 'PUT', body });
			const first = await res.arrayBuffer();
			new Uint8Array(first).fill(0);
			const received = new Uint8Array(await res.arrayBuffer());
			return received.length === 1024 && received.every((byte, i) => byte === sent[i]);
		};
		const padded = new Uint8Array(2048);
		padded.set(sent, 512);
		const empty = await fetch(base, { method: 'PUT', body: new ArrayBuffer(0) });
		const invalid = await fetch(base, { method: 'PUT', body: new Uint8Array([0x61, 0xff, 0x00, 0x62]) });
		return {
			buffer: await same(sent.buffer), array: await same(sent), part: await same(padded.subarray(512, 1536)),
			empty: (await empty.arrayBuffer()).byteLength, emptyText: await empty.text(), invalid: await invalid.text(),
		};
	`)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"buffer": true, "array": true, "part": true, "empty": int64(0), "emptyText": "", "invalid": "a\uFFFD\x00b",
	}, normalize(result.(map[string]any)))
}

func TestFetchParallel(t *testing.T) {
	var running, most atomic.Int32
	result, err := runFetch(t, &fs.Config{}, func(w http.ResponseWriter, r *http.Request) {
		most.Store(max(most.Load(), running.Add(1)))
		defer running.Add(-1)
		time.Sleep(100 * time.Millisecond)
		_, _ = io.WriteString(w, r.URL.Path)
	}, `
		const texts = await Promise.all(Array.from({ length: 25 }, async (_, i) => (await fetch(base + '/' + i)).text()));
		return texts.join();
	`)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(result.(string), "/0,/1,/2,"), result)
	assert.True(t, strings.HasSuffix(result.(string), ",/24"), result)
	assert.Greater(t, most.Load(), int32(1))
	assert.LessOrEqual(t, most.Load(), int32(10))
}

func TestFetchErrors(t *testing.T) {
	small := &fs.PluginConfig{FetchHosts: []string{"*"}, FetchMaxSize: 100, FetchTimeout: 1}
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/large":
			_, _ = w.Write(make([]byte, 101))
		case "/slow":
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		case "/redirect":
			http.Redirect(w, r, "/end", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/invalid":
			_, _ = io.WriteString(w, "{")
		}
	}
	server := httptest.NewServer(http.HandlerFunc(handler))
	defer server.Close()
	plugin := fetchPlugin(t, &fs.Config{PluginConfig: small}, `
		const results = {};
		for (const [name, path, options] of [
			['large', '/large'], ['slow', '/slow'], ['timeout', '/slow', { timeout: 50 }], ['loop', '/loop'],
			['redirect', '/redirect', { redirect: 'error' }], ['mode', '/', { redirect: 'other' }],
			['body', '/', { body: 'x' }], ['object', '/', { method: 'POST', body: { a: 1 } }], ['method', '/', { method: 'A B' }],
			['connect', '/', { method: 'connect' }], ['host', '/', { headers: { Host: 'other' } }],
			['length', '/', { headers: [['content-length', '5']] }], ['proxy', '/', { headers: { 'Proxy-Authorization': 'x' } }],
			['header', '/', { headers: { 'X-A': 'token\r\nX-B: b' } }],
			['headerName', '/', { headers: { 'X A': 'a' } }], ['negative', '/', { timeout: -1 }],
		]) {
			const separator = path === '/' ? '?' : '?';
			results[name] = await fetch(base + path + separator + 'token=hidden', options).then(() => 'no error', e => e.name + ': ' + e.message);
		}
		for (const url of ['http://user:hidden@site.local/', 'ftp://site.local/', '/path', '', 'http://[bad/?token=hidden']) {
			results[url] = await fetch(url).then(() => 'no error', e => e.name + ': ' + e.message);
		}
		results.json = await (await fetch(base + '/invalid')).json().then(() => 'no error', e => e.name);
		return results;
	`)
	result, err := plugin.InvokeJsFunc("run", server.URL)
	require.NoError(t, err)
	results := result.(map[string]any)
	for name, expected := range map[string]string{
		"large": "TypeError: request to 127.0.0.1 failed: the response is too large", "slow": "TimeoutError: ", "timeout": "TimeoutError: ",
		"loop": "too many redirects", "redirect": "redirect", "mode": "TypeError: ", "body": "TypeError: ", "object": "JSON.stringify",
		"method": "TypeError: ", "connect": "TypeError: ", "host": "Host", "length": "content-length", "proxy": "Proxy-Authorization",
		"header": "X-A", "headerName": "TypeError: ", "negative": "TypeError: ", "json": "SyntaxError",
		"http://user:hidden@site.local/": "user name or password", "ftp://site.local/": "http and https", "/path": "TypeError: ",
		"": "TypeError: ", "http://[bad/?token=hidden": "TypeError: ",
	} {
		assert.Contains(t, results[name], expected, name)
	}
	for name, message := range results {
		assert.NotContains(t, message, "hidden", name)
		assert.NotContains(t, message, "X-B", name)
	}
}

func TestFetchRedirect(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/end", http.StatusFound)
			return
		}
		echoHandler(w, r)
	}
	result, err := runFetch(t, &fs.Config{}, handler, `
		const followed = await fetch(base + '/start', { method: 'POST', body: 'x' });
		const manual = await fetch(base + '/start', { redirect: 'manual' });
		return [followed.redirected, followed.url.replace(base, ''), (await followed.json()).method, manual.status, manual.headers.get('location'), manual.redirected];
	`)
	require.NoError(t, err)
	assert.Equal(t, "[true /end GET 302 /end false]", fmt.Sprint(result))
}

func TestFetchHosts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			http.Redirect(w, r, "http://other.example/?token=hidden", http.StatusFound)
		}
	}))
	defer server.Close()
	port := server.URL[strings.LastIndex(server.URL, ":")+1:]
	code := `
		const attempt = url => fetch(url, { timeout: 500 }).then(() => 'ok', e => e.message);
		return Object.fromEntries(await Promise.all(context.map(async url => [url, await attempt(url)])));
	`
	call := func(hosts []string, urls ...string) map[string]any {
		plugin := fetchPlugin(t, &fs.Config{
			PluginConfig: &fs.PluginConfig{FetchHosts: hosts}, OutboundConfig: &fs.OutboundConfig{AllowedNetworks: []string{"127.0.0.1"}},
		}, code)
		result, err := plugin.InvokeJsFunc("run", server.URL, urls)
		require.NoError(t, err)
		return result.(map[string]any)
	}
	const refused = "APP_PLUGIN_FETCH_HOSTS"

	for url, message := range call(nil, server.URL, "https://example.com/?token=hidden", "nonsense") {
		assert.Contains(t, message, refused, url)
		assert.NotContains(t, message, "hidden")
	}

	results := call([]string{"127.0.0.1:" + port}, server.URL, server.URL+"/other", "http://127.0.0.1/", "http://localhost:"+port)
	assert.Equal(t, "ok", results[server.URL])
	assert.Contains(t, results[server.URL+"/other"], "other.example")
	assert.Contains(t, results[server.URL+"/other"], refused)
	assert.NotContains(t, results[server.URL+"/other"], "hidden")
	assert.Contains(t, results["http://127.0.0.1/"], refused)
	assert.Contains(t, results["http://localhost:"+port], refused)

	// The names do not exist, so an allowed host fails later.
	results = call([]string{"API.example.invalid", "*.sub.invalid", "*.port.invalid:8443", "bücher.invalid"},
		"http://api.example.invalid", "https://api.example.INVALID.", "https://api.example.invalid:443", "http://api.example.invalid:80",
		"http://a.sub.invalid", "http://a.b.sub.invalid", "https://a.port.invalid:8443", "http://xn--bcher-kva.invalid", "http://BÜCHER.invalid",
	)
	assert.Len(t, results, 9)
	for url, message := range results {
		assert.NotContains(t, message, refused, url)
	}
	for url, message := range call([]string{"API.example.invalid", "*.sub.invalid", "*.port.invalid:8443"},
		"http://api.example.invalid:8080", "http://api.example.invalid:443", "http://other.example.invalid", "http://sub.invalid",
		"http://evilsub.invalid", "https://a.port.invalid", "http://api.example.invalid.evil.invalid", "http://api.example.invalid@evil.invalid",
	) {
		assert.True(t, strings.Contains(message.(string), refused) || strings.Contains(message.(string), "user name"), "%s: %s", url, message)
	}

	// A permitted host does not permit an internal address.
	results = call([]string{"*"}, "http://127.0.0.2:"+port, "http://169.254.169.254/latest", server.URL)
	assert.Contains(t, results["http://127.0.0.2:"+port], "the address of the host is not allowed")
	assert.Contains(t, results["http://169.254.169.254/latest"], "the address of the host is not allowed")
	assert.Equal(t, "ok", results[server.URL])
}

// The operator sets the maximum of the timeout option.
func TestFetchTimeoutIsLimited(t *testing.T) {
	start := time.Now()
	result, err := runFetch(t, &fs.Config{PluginConfig: &fs.PluginConfig{FetchHosts: []string{"*"}, FetchTimeout: 1}}, slowHandler, `
		return fetch(base, { timeout: 60000 }).then(() => 'response', e => e.name);
	`)
	require.NoError(t, err)
	assert.Equal(t, "TimeoutError", result)
	assert.Less(t, time.Since(start), endLimit)
}

// endLimit is for calls that end early. It is shorter than all that they would wait for
// otherwise: the server, the timers, and the default limit of fetch.
const endLimit = 8 * time.Second

func slowHandler(_ http.ResponseWriter, r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(time.Minute):
	}
}

func TestAbortSignals(t *testing.T) {
	start := time.Now()
	result, err := runFetch(t, &fs.Config{}, slowHandler, `
		const failure = signal => fetch(base, { signal }).then(() => 'response', e => e.name + ' ' + e.message);
		const controller = new AbortController();
		const both = AbortSignal.any([controller.signal, AbortSignal.timeout(60000)]);
		let events = 0;
		both.addEventListener('abort', () => events++);
		setTimeout(() => controller.abort(new Error('own reason')), 100);
		return {
			timeout: await failure(AbortSignal.timeout(100)),
			controller: await failure(both),
			limit: await failure(AbortSignal.any([new AbortController().signal, AbortSignal.timeout(50)])),
			aborted: await failure(AbortSignal.any([AbortSignal.timeout(60000), AbortSignal.abort(new Error('before'))])),
			events, none: AbortSignal.any([]).aborted,
			invalid: [-1, NaN, 'a', undefined].map(ms => { try { AbortSignal.timeout(ms); return ''; } catch (e) { return e.name; } }).join(),
		};
	`)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"timeout": "TimeoutError The operation timed out", "controller": "Error own reason",
		"limit": "TimeoutError The operation timed out", "aborted": "Error before",
		"events": int64(1), "none": false, "invalid": "TypeError,TypeError,TypeError,TypeError",
	}, result)
	assert.Less(t, time.Since(start), endLimit)
}

func TestFetchAbort(t *testing.T) {
	aborted := make(chan struct{}, 1)
	handler := func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			aborted <- struct{}{}
		case <-time.After(time.Minute):
		}
	}
	start := time.Now()
	result, err := runFetch(t, &fs.Config{}, handler, `
		const controller = new AbortController();
		setTimeout(() => controller.abort(), 100);
		const first = await fetch(base, { signal: controller.signal }).catch(e => e.name);
		const second = await fetch(base, { signal: controller.signal }).catch(e => e.name);
		const third = await fetch(base, { signal: AbortSignal.abort(new Error('own reason')) }).catch(e => e.message);
		return [first, second, third, controller.signal.aborted].join();
	`)
	require.NoError(t, err)
	assert.Equal(t, "AbortError,AbortError,own reason,true", result)
	assert.Less(t, time.Since(start), endLimit)
	select {
	case <-aborted:
	case <-time.After(3 * time.Second):
		t.Error("the request goes on")
	}
}

func TestFetchInHook(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.URL.Path) }))
	defer server.Close()
	app, plugin := newAccessPlugin(t, &fs.Config{PluginConfig: &fs.PluginConfig{FetchHosts: []string{"*"}}}, `
		const base = '`+server.URL+`';
		const PreDBCreate = async (c, schema, data) => {
			if (schema.name !== 'role') return;
			data.Set('description', await (await fetch(base + '/hook')).text());
		};
		const Config = config => config.OnPreDBCreate(PreDBCreate);
		export default { Config, PreDBCreate };
	`)
	require.NoError(t, plugin.Config())
	role, err := db.Create[*entity.Entity](t.Context(), app.DB(), map[string]any{"name": "fetched"}, "role")
	require.NoError(t, err)
	assert.Equal(t, "/hook", role.Get("description"))
}

// The function must end in time, and its runtime must not be used again.
func TestFetchPluginTimeout(t *testing.T) {
	released := make(chan struct{}, 10)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			released <- struct{}{}
		case <-time.After(20 * time.Second):
		}
	}))
	defer server.Close()

	for name, code := range map[string]string{
		"await":  `await fetch(base);`,
		"catch":  `for (;;) await fetch(base).catch(() => {});`,
		"unused": `fetch(base); await sleep(100000);`,
	} {
		t.Run(name, func(t *testing.T) {
			plugin := fetchPlugin(t, &fs.Config{PluginTimeout: 1}, code)
			start := time.Now()
			_, err := plugin.InvokeJsFunc("run", server.URL)
			require.Error(t, err)
			assert.Less(t, time.Since(start), 4*time.Second)
			select {
			case <-released:
			case <-time.After(3 * time.Second):
				t.Error("the request goes on")
			}
			count, err := plugin.InvokeJsFunc("count")
			require.NoError(t, err)
			assert.EqualValues(t, 1, count)
		})
	}
}

// A request that the function does not wait for must not go on in the next call.
func TestFetchWithoutAwait(t *testing.T) {
	released := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			released <- struct{}{}
		case <-time.After(5 * time.Second):
		}
	}))
	defer server.Close()
	plugin := fetchPlugin(t, &fs.Config{}, `
		fetch(base).finally(() => { globalThis.calls = 100; });
		await sleep(200);
		return 'done';
	`)
	result, err := plugin.InvokeJsFunc("run", server.URL)
	require.NoError(t, err)
	assert.Equal(t, "done", result)
	select {
	case <-released:
	case <-time.After(3 * time.Second):
		t.Error("the request goes on")
	}
	count, err := plugin.InvokeJsFunc("count")
	require.NoError(t, err)
	assert.EqualValues(t, 1, count)
}

// The response arrives while the function runs, but the code that waits for it can not
// run before the end of the function.
func TestFetchResponseWithoutAwait(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	defer server.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	go func() {
		if conn, err := listener.Accept(); err == nil {
			time.Sleep(500 * time.Millisecond)
			_ = conn.Close()
		}
	}()

	config := mailConfig("127.0.0.1", listener.Addr().(*net.TCPAddr).Port)
	config.PluginConfig = &fs.PluginConfig{FetchHosts: []string{"*"}, Mail: true}
	_, plugin := newAccessPlugin(t, config, `
		let responses = 0;
		const start = base => {
			fetch(base).then(() => { responses++; });
			try { $mailer().Send({ to: 'a@site.local', subject: 's', body: 'b' }); } catch {}
		};
		const count = async () => { await new Promise(r => setTimeout(r, 100)); return responses; };
		export default { start, count };
	`)
	began := time.Now()
	_, err = plugin.InvokeJsFunc("start", server.URL)
	require.NoError(t, err)
	require.Greater(t, time.Since(began), 400*time.Millisecond, "the function did not wait for the mail server")
	count, err := plugin.InvokeJsFunc("count")
	require.NoError(t, err)
	assert.EqualValues(t, 0, count, "code of the first call ran in the second one")
}

func TestFetchContextIsCanceled(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Minute):
		}
	}))
	defer server.Close()
	plugin := fetchPlugin(t, &fs.Config{}, `await fetch(base);`)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	_, err := plugin.InvokeJsFunc("run", server.URL, ctx)
	require.ErrorContains(t, err, "canceled")
	assert.Less(t, time.Since(start), endLimit)
}

// A plugin can bring its own version of a global.
func TestFetchKeepsGlobalsOfThePlugin(t *testing.T) {
	_, plugin := newAccessPlugin(t, &fs.Config{}, `
		globalThis.fetch = () => 'own fetch';
		const run = () => fetch();
		export default { run };
	`)
	result, err := plugin.InvokeJsFunc("run")
	require.NoError(t, err)
	assert.Equal(t, "own fetch", result)
}

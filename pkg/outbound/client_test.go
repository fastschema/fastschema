package outbound_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/pkg/outbound"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// localClient can only reach 127.0.0.1, where the test servers are.
func localClient(t *testing.T, config outbound.Config) *outbound.Client {
	networks, err := outbound.ParseNetworks([]string{"127.0.0.1"})
	require.NoError(t, err)
	config.AllowedNetworks = networks
	client := outbound.New(config)
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func startServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func portOf(t *testing.T, server *httptest.Server) string {
	u, err := url.Parse(server.URL)
	require.NoError(t, err)
	return u.Port()
}

func get(client *outbound.Client, target string, options outbound.Options) (*http.Response, string, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	if err != nil {
		return nil, "", err
	}
	res, err := client.Do(req, options)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	return res, string(body), err
}

func TestRequest(t *testing.T) {
	server := startServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Method", r.Method)
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write(append(body, []byte(r.Header.Get("X-Test"))...))
	})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL, strings.NewReader("body "))
	require.NoError(t, err)
	req.Header.Set("X-Test", "header")

	res, err := localClient(t, outbound.Config{}).Do(req, outbound.Options{})
	require.NoError(t, err)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusTeapot, res.StatusCode)
	assert.Equal(t, "POST", res.Header.Get("X-Method"))
	assert.Equal(t, "body header", string(body))
}

func TestForbiddenTargets(t *testing.T) {
	var calls atomic.Int32
	server := startServer(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	port := portOf(t, server)
	client := outbound.New(outbound.Config{})
	client.SetResolver(newDNSServer(t, map[string][]string{
		"internal.example": {"127.0.0.1"},
		"many.example":     {"127.0.0.1", "10.0.0.1", "::1"},
		"mapped.example":   {"::ffff:127.0.0.1"},
	}).resolver())

	for _, host := range []string{
		"127.0.0.1", "localhost", "[::1]", "[::ffff:127.0.0.1]", "0.0.0.0",
		"internal.example", "INTERNAL.example.", "many.example", "mapped.example",
	} {
		_, _, err := get(client, "http://"+host+":"+port+"/?token=secret", outbound.Options{Timeout: 5 * time.Second})
		if host == "localhost" && err != nil && !errors.Is(err, outbound.ErrAddressNotAllowed) {
			continue // The resolver of the test may not know it.
		}
		require.ErrorIs(t, err, outbound.ErrAddressNotAllowed, host)
		assert.NotContains(t, err.Error(), "secret")
		if host == "internal.example" || host == "many.example" {
			assert.NotContains(t, err.Error(), "127.0.0.1")
			assert.NotContains(t, err.Error(), "10.0.0.1")
		}
	}
	assert.Zero(t, calls.Load())
}

func TestNameWithGoodAndBadAddress(t *testing.T) {
	server := startServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "good") })
	client := localClient(t, outbound.Config{})
	client.SetResolver(newDNSServer(t, map[string][]string{
		"bad-first.example":  {"127.0.0.2", "10.0.0.1", "127.0.0.1"},
		"good-first.example": {"127.0.0.1", "127.0.0.2"},
	}).resolver())

	for _, host := range []string{"bad-first.example", "good-first.example"} {
		_, body, err := get(client, "http://"+host+":"+portOf(t, server), outbound.Options{})
		require.NoError(t, err, host)
		assert.Equal(t, "good", body)
	}

	// The allowed address does not answer, so this is an error of the network.
	port := portOf(t, server)
	server.Close()
	_, _, err := get(client, "http://bad-first.example:"+port, outbound.Options{})
	require.Error(t, err)
	assert.NotErrorIs(t, err, outbound.ErrAddressNotAllowed)
	assert.NotContains(t, err.Error(), "127.0.0")
}

func TestDNSRebinding(t *testing.T) {
	server := startServer(t, func(http.ResponseWriter, *http.Request) {})
	dns := newDNSServer(t, map[string][]string{"rebind.example": {"127.0.0.1"}})
	client := localClient(t, outbound.Config{})
	client.SetResolver(dns.resolver())
	target := "http://rebind.example:" + portOf(t, server)

	_, _, err := get(client, target, outbound.Options{})
	require.NoError(t, err)

	dns.set("rebind.example", "127.0.0.2")
	client.CloseIdleConnections()
	_, _, err = get(client, target, outbound.Options{})
	assert.ErrorIs(t, err, outbound.ErrAddressNotAllowed)
}

func TestRefusedURLs(t *testing.T) {
	client := localClient(t, outbound.Config{})
	for _, target := range []string{
		"ftp://127.0.0.1/", "file:///etc/passwd", "gopher://127.0.0.1/", "//127.0.0.1/", "/path", "http://", "http:opaque",
		"http://user@127.0.0.1/", "http://user:pass@127.0.0.1/", "http://@127.0.0.1/",
	} {
		_, _, err := get(client, target, outbound.Options{})
		require.ErrorIs(t, err, outbound.ErrURLNotAllowed, target)
		assert.NotContains(t, err.Error(), "pass@")
	}
}

func TestInvalidHeaders(t *testing.T) {
	client := localClient(t, outbound.Config{})
	for name, value := range map[string]string{"X-Key": "secret\r\nX-Other: a", "X Key": "secret"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1/", nil)
		require.NoError(t, err)
		req.Header[name] = []string{value}
		_, err = client.Do(req, outbound.Options{})
		require.ErrorIs(t, err, outbound.ErrInvalidHeader)
		assert.NotContains(t, err.Error(), "secret")
	}
}

func TestCheckURL(t *testing.T) {
	errHost := errors.New("this host is not on the list")
	server := startServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/refused?token=secret", http.StatusFound)
		}
	})
	options := outbound.Options{MaxRedirects: 5, CheckURL: func(u *url.URL) error {
		if u.Path == "/refused" {
			return errHost
		}
		return nil
	}}
	client := localClient(t, outbound.Config{})

	for _, path := range []string{"/refused", "/redirect"} {
		_, _, err := get(client, server.URL+path, options)
		require.ErrorIs(t, err, errHost, path)
		assert.Contains(t, err.Error(), errHost.Error())
		assert.NotContains(t, err.Error(), "secret")
	}
}

func TestProxyOfEnvironmentIsIgnored(t *testing.T) {
	var proxied atomic.Bool
	proxy := startServer(t, func(http.ResponseWriter, *http.Request) { proxied.Store(true) })
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "ALL_PROXY"} {
		t.Setenv(name, proxy.URL)
	}
	client := outbound.New(outbound.Config{})
	client.SetResolver(newDNSServer(t, map[string][]string{"internal.example": {"10.0.0.1"}}).resolver())

	_, _, err := get(client, "http://internal.example/", outbound.Options{})
	assert.ErrorIs(t, err, outbound.ErrAddressNotAllowed)
	assert.False(t, proxied.Load())
}

func TestTimeout(t *testing.T) {
	stop := make(chan struct{})
	server := startServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/body" {
			_, _ = io.WriteString(w, "part")
			w.(http.Flusher).Flush()
		}
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	})
	defer close(stop)
	client := localClient(t, outbound.Config{})

	for _, path := range []string{"/headers", "/body"} {
		start := time.Now()
		_, _, err := get(client, server.URL+path, outbound.Options{Timeout: 200 * time.Millisecond})
		require.ErrorIs(t, err, context.DeadlineExceeded, path)
		assert.NotContains(t, err.Error(), "127.0.0.1:")
		assert.Less(t, time.Since(start), 3*time.Second)
	}

	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	time.AfterFunc(100*time.Millisecond, cancel)
	_, err = client.Do(req, outbound.Options{Timeout: time.Minute})
	assert.ErrorIs(t, err, context.Canceled)
}

func TestResponseSize(t *testing.T) {
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	_, _ = writer.Write(make([]byte, 1<<20))
	require.NoError(t, writer.Close())

	server := startServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gzip":
			assert.Equal(t, "gzip", r.Header.Get("Accept-Encoding"))
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(zipped.Bytes())
		case "/chunked":
			for range 11 {
				_, _ = w.Write(make([]byte, 100))
				w.(http.Flusher).Flush()
			}
		default:
			_, _ = w.Write(make([]byte, 1000))
		}
	})
	client := localClient(t, outbound.Config{})

	_, body, err := get(client, server.URL, outbound.Options{MaxResponseSize: 1000})
	require.NoError(t, err)
	assert.Len(t, body, 1000)

	for path, limit := range map[string]int64{"/": 999, "/chunked": 1000, "/gzip": 1<<20 - 1} {
		_, body, err := get(client, server.URL+path, outbound.Options{MaxResponseSize: limit})
		require.ErrorIs(t, err, outbound.ErrResponseTooLarge, path)
		assert.LessOrEqual(t, int64(len(body)), limit)
	}
	assert.Less(t, zipped.Len(), 10000)
}

func TestResponseHeaderSize(t *testing.T) {
	server := startServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Large", strings.Repeat("a", 20<<10))
	})
	_, _, err := get(localClient(t, outbound.Config{MaxHeaderSize: 10 << 10}), server.URL, outbound.Options{})
	require.Error(t, err)
	_, _, err = get(localClient(t, outbound.Config{MaxHeaderSize: 30 << 10}), server.URL, outbound.Options{})
	assert.NoError(t, err)
}

func TestTLS(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()

	_, _, err := get(localClient(t, outbound.Config{}), server.URL, outbound.Options{})
	require.ErrorContains(t, err, "certificate")

	client := localClient(t, outbound.Config{})
	client.TrustCertificate(server.Certificate())
	res, _, err := get(client, server.URL, outbound.Options{})
	require.NoError(t, err)
	assert.Equal(t, 2, res.ProtoMajor)

	old := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	old.TLS = &tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11}
	old.StartTLS()
	defer old.Close()
	client = localClient(t, outbound.Config{})
	client.TrustCertificate(old.Certificate())
	_, _, err = get(client, old.URL, outbound.Options{})
	assert.Error(t, err)
}

func TestConnectionsAreReleased(t *testing.T) {
	var open atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, 100<<10))
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			open.Add(1)
		case http.StateClosed:
			open.Add(-1)
		}
	}
	server.Start()
	defer server.Close()

	client := localClient(t, outbound.Config{})
	before := runtime.NumGoroutine()
	for i := range 50 {
		limit := int64(200 << 10)
		if i%2 == 0 {
			limit = 10
		}
		_, _, _ = get(client, server.URL, outbound.Options{MaxResponseSize: limit, Timeout: time.Minute})
	}
	assert.Eventually(t, func() bool { return open.Load() <= 2 }, 5*time.Second, 10*time.Millisecond)

	client.CloseIdleConnections()
	assert.Eventually(t, func() bool {
		return open.Load() == 0 && runtime.NumGoroutine() <= before+2
	}, 5*time.Second, 10*time.Millisecond)
}

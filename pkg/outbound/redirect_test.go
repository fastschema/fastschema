package outbound_test

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/fastschema/fastschema/pkg/outbound"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRedirectLimit(t *testing.T) {
	var calls atomic.Int32
	server := startServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/xxx" {
			http.Redirect(w, r, r.URL.Path+"x", http.StatusFound)
		}
	})
	client := localClient(t, outbound.Config{})

	res, _, err := get(client, server.URL+"/", outbound.Options{})
	require.NoError(t, err)
	assert.Equal(t, http.StatusFound, res.StatusCode)
	assert.Equal(t, "/x", res.Header.Get("Location"))
	assert.EqualValues(t, 1, calls.Load())

	res, _, err = get(client, server.URL+"/", outbound.Options{MaxRedirects: 3})
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, "/xxx", res.Request.URL.Path)

	_, _, err = get(client, server.URL+"/", outbound.Options{MaxRedirects: 2})
	assert.ErrorIs(t, err, outbound.ErrTooManyRedirects)
}

func TestRedirectToForbiddenTarget(t *testing.T) {
	var target atomic.Value
	server := startServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.Load().(string))
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	client := localClient(t, outbound.Config{})
	client.SetResolver(newDNSServer(t, map[string][]string{"internal.example": {"10.0.0.1"}}).resolver())

	for location, expected := range map[string]error{
		"http://127.0.0.2/?token=secret":  outbound.ErrAddressNotAllowed,
		"http://169.254.169.254/latest":   outbound.ErrAddressNotAllowed,
		"http://internal.example/":        outbound.ErrAddressNotAllowed,
		"file:///etc/passwd":              outbound.ErrURLNotAllowed,
		"http://user:secret@127.0.0.1:1/": outbound.ErrURLNotAllowed,
	} {
		target.Store(location)
		_, _, err := get(client, server.URL, outbound.Options{MaxRedirects: 5})
		require.ErrorIs(t, err, expected, location)
		assert.NotContains(t, err.Error(), "secret")
		assert.NotContains(t, err.Error(), "10.0.0.1")
	}
}

func TestRedirectHeaders(t *testing.T) {
	received := make(chan http.Header, 1)
	record := func(_ http.ResponseWriter, r *http.Request) { received <- r.Header.Clone() }
	other := startServer(t, record)
	var otherURL string
	server := startServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/end", http.StatusTemporaryRedirect)
		case "/other":
			http.Redirect(w, r, otherURL, http.StatusTemporaryRedirect)
		case "/subdomain":
			http.Redirect(w, r, "http://sub.api.example:"+strings.Split(r.Host, ":")[1]+"/end", http.StatusTemporaryRedirect)
		default:
			record(w, r)
		}
	})
	otherURL = other.URL
	client := localClient(t, outbound.Config{})
	client.SetResolver(newDNSServer(t, map[string][]string{
		"api.example": {"127.0.0.1"}, "sub.api.example": {"127.0.0.1"},
	}).resolver())

	for path, kept := range map[string]bool{"/same": true, "/other": false, "/subdomain": false} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://api.example:"+portOf(t, server)+path+"?key=secret", strings.NewReader("{}"))
		require.NoError(t, err)
		req.Header.Set("Authorization", "secret")
		req.Header.Set("Cookie", "secret")
		req.Header.Set("X-Api-Key", "secret")
		req.Header.Set("Accept", "text/plain")
		req.Header.Set("Content-Type", "application/json")

		res, err := client.Do(req, outbound.Options{MaxRedirects: 5})
		require.NoError(t, err, path)
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()

		headers := <-received
		for _, name := range []string{"Authorization", "Cookie", "X-Api-Key"} {
			assert.Equal(t, kept, headers.Get(name) == "secret", "%s %s", path, name)
		}
		assert.Equal(t, "text/plain", headers.Get("Accept"))
		assert.Equal(t, "application/json", headers.Get("Content-Type"))
		assert.Empty(t, headers.Get("Referer"))
	}
}

// The headers must not come back when the other host redirects to the first one.
func TestRedirectHeadersAfterReturn(t *testing.T) {
	received := make(chan http.Header, 1)
	var serverURL string
	other := startServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, serverURL+"/end", http.StatusFound)
	})
	server := startServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/end" {
			received <- r.Header.Clone()
			return
		}
		http.Redirect(w, r, other.URL, http.StatusFound)
	})
	serverURL = server.URL

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	req.Header.Set("X-Api-Key", "secret")
	res, err := localClient(t, outbound.Config{}).Do(req, outbound.Options{MaxRedirects: 5})
	require.NoError(t, err)
	_ = res.Body.Close()
	assert.Empty(t, (<-received).Get("X-Api-Key"))
}

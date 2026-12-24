package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunningServer(t *testing.T) {
	serve := func(t *testing.T, path, body string) (url, port string) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != path {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(server.Close)
		_, port, err := net.SplitHostPort(server.Listener.Addr().String())
		require.NoError(t, err)
		return server.URL, port
	}
	writeEnv := func(t *testing.T, content string) string {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "data"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "data", ".env"), []byte(content), 0o600))
		return dir
	}
	const methods = `{"data":[]}`
	t.Setenv("APP_API_BASE_NAME", "")

	t.Run("port of the environment", func(t *testing.T) {
		url, port := serve(t, "/api/auth/methods", methods)
		t.Setenv("APP_PORT", port)
		assert.Equal(t, url, runningServer(t.TempDir()))
	})

	t.Run("port and API name of the env file", func(t *testing.T) {
		url, port := serve(t, "/v1/auth/methods", methods)
		t.Setenv("APP_PORT", "")
		assert.Equal(t, url, runningServer(writeEnv(t, "APP_PORT="+port+"\nAPP_API_BASE_NAME=v1\n")))
	})

	t.Run("another program", func(t *testing.T) {
		_, port := serve(t, "/api/auth/methods", "<html></html>")
		t.Setenv("APP_PORT", port)
		assert.Empty(t, runningServer(t.TempDir()))
	})

	t.Run("nothing is running", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		_, port, err := net.SplitHostPort(listener.Addr().String())
		require.NoError(t, err)
		require.NoError(t, listener.Close())
		t.Setenv("APP_PORT", port)
		assert.Empty(t, runningServer(t.TempDir()))
	})
}

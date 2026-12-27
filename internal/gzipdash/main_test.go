package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/pkg/gzipfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun(t *testing.T) {
	t.Chdir(t.TempDir())
	files := map[string]string{
		"dash/index.html": "<p>index</p>", "dash/assets/app.js": "let a = 1", "dash/assets/app.css": "p {}",
	}
	for name, content := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o755))
		require.NoError(t, os.WriteFile(name, []byte(content), 0o600))
	}
	require.NoError(t, os.MkdirAll("copy/dash/assets", 0o755))
	require.NoError(t, os.WriteFile("copy/dash/assets/old.js.gz", nil, 0o600))

	require.NoError(t, run("dash", "copy"))
	copied := gzipfs.New(os.DirFS("copy"))
	for name, content := range files {
		read, err := fs.ReadFile(copied, name)
		require.NoError(t, err)
		assert.Equal(t, content, string(read))
	}
	assert.FileExists(t, "copy/dash/assets/app.js.gz")
	assert.NoFileExists(t, "copy/dash/assets/app.js")
	assert.NoFileExists(t, "copy/dash/assets/old.js.gz")

	assert.Error(t, run("missing", "copy"))
}

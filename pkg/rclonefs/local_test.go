package rclonefs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rclone/rclone/backend/local"
	"github.com/stretchr/testify/assert"
)

func TestNewLocal(t *testing.T) {
	// Create a temporary directory for testing
	tmpDir, err := os.MkdirTemp("", "rclonefs")
	assert.NoError(t, err)
	defer os.RemoveAll(tmpDir)

	// Create a test configuration
	config := &RcloneLocalConfig{
		Name:       "test",
		Root:       tmpDir,
		BaseURL:    "http://example.com",
		PublicPath: "/public",
	}

	// Call the NewLocal function
	disk, err := NewLocal(config)
	assert.NoError(t, err)

	// Assert that the returned disk is of type *RcloneLocal
	rl, ok := disk.(*RcloneLocal)
	assert.True(t, ok)

	// Assert that the disk name is set correctly
	assert.Equal(t, config.Name, rl.DiskName)

	// Assert that the root directory is created
	_, err = os.Stat(config.Root)
	assert.NoError(t, err)

	// Assert that the base URL is set correctly
	assert.Equal(t, config.BaseURL, rl.config.BaseURL)

	// Assert that the file system driver is created correctly
	fs, ok := rl.Fs.(*local.Fs)
	assert.True(t, ok)
	assert.Equal(t, rl.DiskName, fs.Name())
	// On Windows, rclone returns the root as an extended path.
	wantRoot, err := os.Stat(rl.Root())
	assert.NoError(t, err)
	root, err := os.Stat(filepath.FromSlash(fs.Root()))
	assert.NoError(t, err)
	assert.True(t, os.SameFile(wantRoot, root), fs.Root())
	assert.Equal(t, "/public", rl.LocalPublicPath())
}

func TestRcloneLocalDeleteCompressedCopies(t *testing.T) {
	dir := t.TempDir()
	disk, err := NewLocal(&RcloneLocalConfig{Name: "test", Root: dir})
	assert.NoError(t, err)
	for _, name := range []string{"a.txt", "a.txt.fasthttp.gz", "a.txt.fasthttp.br", "b.txt", "b.txt.fasthttp.gz"} {
		assert.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("test"), 0o600))
	}

	assert.NoError(t, disk.Delete(t.Context(), "a.txt"))
	entries, err := filepath.Glob(filepath.Join(dir, "*"))
	assert.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dir, "b.txt"), filepath.Join(dir, "b.txt.fasthttp.gz")}, entries)
	assert.Error(t, disk.Delete(t.Context(), "a.txt"))
}

func TestRcloneLocalURLPublicPath(t *testing.T) {
	for _, tt := range []struct{ baseURL, publicPath, want string }{
		{"http://localhost:8000/files", "/files", "http://localhost:8000/files/2024/a.txt"},
		{"http://localhost:8000/files/", "/files/", "http://localhost:8000/files/2024/a.txt"},
		{"http://localhost:8000/files", "files", "http://localhost:8000/files/2024/a.txt"},
		{"http://localhost:8000", "/files", "http://localhost:8000/files/2024/a.txt"},
		{"http://localhost:8000/", "/files", "http://localhost:8000/files/2024/a.txt"},
		{"https://example.com/app", "/files", "https://example.com/app/files/2024/a.txt"},
		{"https://example.com/app/files", "/files", "https://example.com/app/files/2024/a.txt"},
		{"https://example.com/myfiles", "/files", "https://example.com/myfiles/files/2024/a.txt"},
		{"https://example.com/public/files", "/public/files", "https://example.com/public/files/2024/a.txt"},
		{"https://cdn.example.com", "", "https://cdn.example.com/2024/a.txt"},
		{"https://example.com", "/", "https://example.com/2024/a.txt"},
		{"/files", "/files", "/files/2024/a.txt"},
		{"", "/files", "files/2024/a.txt"},
	} {
		config := &RcloneLocalConfig{Name: "test", BaseURL: tt.baseURL, PublicPath: tt.publicPath}
		assert.Equal(t, tt.want, (&RcloneLocal{config: config}).URL("2024/a.txt"), "%q + %q", tt.baseURL, tt.publicPath)

		config = &RcloneLocalConfig{
			Name: "test", PublicPath: tt.publicPath, GetBaseURL: func() string { return tt.baseURL },
		}
		assert.Equal(t, tt.want, (&RcloneLocal{config: config}).URL("2024/a.txt"), "%q + %q", tt.baseURL, tt.publicPath)
	}
}

func TestRcloneLocalURL(t *testing.T) {
	// Create a temporary directory for testing
	tmpDir, err := os.MkdirTemp("", "rclonefs")
	assert.NoError(t, err)
	defer os.RemoveAll(tmpDir)

	// Create a test configuration
	cfg := &RcloneLocalConfig{
		Name:    "test",
		Root:    tmpDir,
		BaseURL: "http://example.com",
	}

	// Create a new RcloneLocal instance
	rl, err := NewLocal(cfg)
	assert.NoError(t, err)

	// Test the URL method with a file path
	filepath := "file.txt"
	expectedURL := "http://example.com/file.txt"
	actualURL := rl.URL(filepath)
	assert.Equal(t, expectedURL, actualURL)

	// Test the URL method with an empty file path
	emptyFilepath := ""
	expectedEmptyURL := "http://example.com"
	actualEmptyURL := rl.URL(emptyFilepath)
	assert.Equal(t, expectedEmptyURL, actualEmptyURL)

	localDisk, ok := rl.(*RcloneLocal)
	assert.True(t, ok)

	localDisk.config.GetBaseURL = func() string {
		return "http://custom-url.com"
	}

	customURL := "custom-file.txt"
	expectedCustomURL := "http://custom-url.com/custom-file.txt"
	actualCustomURL := localDisk.URL(customURL)
	assert.Equal(t, expectedCustomURL, actualCustomURL)
}

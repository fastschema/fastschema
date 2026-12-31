package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testClient(t *testing.T) db.Client {
	t.Helper()
	builder, err := schema.NewBuilderFromSchemas("", nil, fs.SystemSchemaTypes...)
	require.NoError(t, err)
	client, err := entdbadapter.NewTestClient(t.TempDir(), builder)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func setFreeSpace(t *testing.T, free func() (uint64, error)) {
	t.Helper()
	before := freeSpace
	freeSpace = func(string) (uint64, error) { return free() }
	t.Cleanup(func() { freeSpace = before })
}

func filesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestCreateFile(t *testing.T) {
	client, dir := testClient(t), t.TempDir()
	path, options := filepath.Join(dir, "a"+Extension), Options{Passphrase: testPassphrase}
	calls := 0
	options.Progress = func(p Progress) { calls++; assert.Positive(t, p.TablesTotal) }
	info, manifest, size, err := CreateFile(t.Context(), path, client, options)
	require.NoError(t, err)
	assert.Len(t, manifest.Tables, len(info.Tables))
	assert.Greater(t, calls, len(info.Tables))
	stat, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, stat.Size(), size)
	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0600), stat.Mode().Perm())
	}
	assert.Equal(t, []string{"a" + Extension}, filesIn(t, dir))

	_, _, _, err = CreateFile(t.Context(), path, client, options)
	require.ErrorContains(t, err, "exists")
	assert.Equal(t, stat.Size(), size, "the other file stays")
	assert.Equal(t, []string{"a" + Extension}, filesIn(t, dir))
}

func TestCreateFileWithoutSpace(t *testing.T) {
	client, dir := testClient(t), t.TempDir()
	path, options := filepath.Join(dir, "a"+Extension), Options{Passphrase: testPassphrase}
	setFreeSpace(t, func() (uint64, error) { return minFreeSpace - 1, nil })
	_, _, _, err := CreateFile(t.Context(), path, client, options)
	require.ErrorIs(t, err, ErrNoSpace)
	assert.Empty(t, filesIn(t, dir))

	setFreeSpace(t, func() (uint64, error) { return 0, errors.ErrUnsupported })
	_, _, _, err = CreateFile(t.Context(), path, client, options)
	require.NoError(t, err)
}

func TestFileWriter(t *testing.T) {
	free, asked := uint64(minFreeSpace), 0
	setFreeSpace(t, func() (uint64, error) { asked++; return free, nil })
	ctx, cancel := context.WithCancel(t.Context())
	file, err := os.Create(filepath.Join(t.TempDir(), "a"))
	require.NoError(t, err)
	defer file.Close()
	w := &fileWriter{ctx: ctx, w: file}
	block := make([]byte, spaceInterval/2)
	for range 4 {
		_, err := w.Write(block)
		require.NoError(t, err)
	}
	assert.Equal(t, 1, asked)
	free--
	_, err = w.Write(block)
	require.ErrorIs(t, err, ErrNoSpace, "the disk gets full during the backup")
	cancel()
	_, err = w.Write(block)
	require.ErrorIs(t, err, context.Canceled)
}

// Nothing stays of a backup that ends with an error.
func TestCreateFileRemovesItsFile(t *testing.T) {
	client, dir := testClient(t), t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	options := Options{Passphrase: testPassphrase, Progress: func(p Progress) {
		if p.Tables == 2 {
			assert.Equal(t, []string{"a" + partialExtension}, filesIn(t, dir))
			cancel()
		}
	}}
	_, _, _, err := CreateFile(ctx, filepath.Join(dir, "a"), client, options)
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, filesIn(t, dir))

	_, _, _, err = CreateFile(t.Context(), filepath.Join(dir, "a"), client, Options{Passphrase: "short"})
	require.ErrorContains(t, err, "at least 12 characters")
	assert.Empty(t, filesIn(t, dir))
	_, _, _, err = CreateFile(t.Context(), filepath.Join(dir, "missing", "a"), client, options)
	require.Error(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "b"+partialExtension), nil, 0600))
	require.NoError(t, RemoveFile(filepath.Join(dir, "b")))
	assert.Empty(t, filesIn(t, dir))
}

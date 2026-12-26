package gzipfs_test

import (
	"bytes"
	"compress/gzip"
	"hash/crc32"
	"io"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/fastschema/fastschema/pkg/gzipfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func compress(t *testing.T, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	_, err := writer.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return buf.Bytes()
}

func TestFS(t *testing.T) {
	stored := compress(t, "let a = 1")
	files := gzipfs.New(fstest.MapFS{
		"dash/index.html": {Data: []byte("<p>index</p>")},
		"dash/app.js.gz":  {Data: stored},
		"dash/empty.js.gz": {
			Data: compress(t, ""),
		},
		"dash/broken.js.gz": {Data: []byte("abc")},
	})

	for name, content := range map[string]string{
		"dash/index.html": "<p>index</p>", "dash/app.js": "let a = 1", "dash/empty.js": "",
	} {
		read, err := fs.ReadFile(files, name)
		require.NoError(t, err, name)
		assert.Equal(t, content, string(read))
		info, err := fs.Stat(files, name)
		require.NoError(t, err, name)
		assert.Equal(t, int64(len(content)), info.Size())
	}

	_, err := files.Open("dash/missing.js")
	assert.ErrorIs(t, err, fs.ErrNotExist)
	_, err = files.Open("dash/broken.js")
	assert.Error(t, err)

	entries, err := files.ReadDir("dash")
	require.NoError(t, err)
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	assert.Equal(t, []string{"app.js", "broken.js", "empty.js", "index.html"}, names)
	info, err := entries[0].Info()
	require.NoError(t, err)
	assert.Equal(t, "app.js", info.Name())
	assert.Equal(t, int64(9), info.Size())

	server := files.HTTP()
	opened, err := server.Open("/dash/app.js")
	require.NoError(t, err)
	file, ok := opened.(*gzipfs.File)
	require.True(t, ok)
	assert.Equal(t, crc32.ChecksumIEEE([]byte("let a = 1")), file.Checksum())
	_, err = file.Readdir(-1)
	assert.Error(t, err)

	compressed, size, err := file.Compressed()
	require.NoError(t, err)
	data, err := io.ReadAll(compressed)
	require.NoError(t, err)
	assert.Equal(t, stored, data)
	assert.Equal(t, int64(len(stored)), size)
	assert.NoError(t, compressed.Close())
	_, err = file.Read(make([]byte, 1))
	assert.ErrorIs(t, err, fs.ErrClosed)
	assert.NoError(t, file.Close())

	opened, err = server.Open("/dash/app.js")
	require.NoError(t, err)
	_, err = opened.Seek(4, io.SeekStart)
	require.NoError(t, err)
	rest, err := io.ReadAll(opened)
	require.NoError(t, err)
	assert.Equal(t, "a = 1", string(rest))
	assert.NoError(t, opened.Close())

	_, err = server.Open("/dash/index.html")
	assert.NoError(t, err)
	_, err = server.Open("/dash/missing.js")
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

func TestBrokenFiles(t *testing.T) {
	broken := compress(t, "let a = 1")
	broken[12] ^= 0xff
	files := gzipfs.New(fstest.MapFS{
		"header.js.gz": {Data: []byte("this is not a gzip file")},
		"data.js.gz":   {Data: broken},
	})

	for _, name := range []string{"header.js", "data.js"} {
		file, err := files.Open(name)
		require.NoError(t, err)
		_, err = file.Read(make([]byte, 1))
		assert.Error(t, err)
		_, err = file.(io.Seeker).Seek(0, io.SeekStart)
		assert.Error(t, err)
		assert.NoError(t, file.Close())

		_, _, err = file.(*gzipfs.File).Compressed()
		assert.ErrorIs(t, err, fs.ErrClosed)
	}

	_, err := files.ReadDir("missing")
	assert.ErrorIs(t, err, fs.ErrNotExist)

	// The length and the checksum are at the end of the file.
	_, err = gzipfs.New(noSeekFS{fstest.MapFS{"app.js.gz": {Data: broken}}}).Open("app.js")
	assert.ErrorContains(t, err, "seeking")
}

type noSeekFS struct{ fs.FS }

func (f noSeekFS) Open(name string) (fs.File, error) {
	file, err := f.FS.Open(name)
	return struct{ fs.File }{file}, err
}

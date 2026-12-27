package restfulresolver_test

import (
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	rr "github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// zeros is a file that is only created while it is read.
type zeros struct {
	left   int64
	ctx    context.Context
	closed *atomic.Int32
}

func (z *zeros) Read(p []byte) (int, error) {
	if err := z.ctx.Err(); err != nil {
		return 0, err
	}
	if z.left == 0 {
		return 0, io.EOF
	}
	n := min(int64(len(p)), z.left)
	clear(p[:n])
	z.left -= n
	return int(n), nil
}

func (z *zeros) Close() error {
	z.closed.Add(1)
	return nil
}

func newContentResolver(t *testing.T, size int64, openError error) (*rr.RestfulResolver, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	opened, closed := &atomic.Int32{}, &atomic.Int32{}
	resources := fs.NewResourcesManager()
	resources.Add(fs.Get("content", func(fs.Context, any) (*fs.HTTPResponse, error) {
		return &fs.HTTPResponse{
			Header: http.Header{"Content-Type": {"video/mp4"}, "Cache-Control": {"private, max-age=60"}},
			Content: &fs.FileContent{
				Size: size, ModTime: time.Unix(1_800_000_000, 0),
				Open: func(ctx context.Context, _, length int64) (io.ReadCloser, error) {
					if openError != nil {
						return nil, openError
					}
					opened.Add(1)
					return &zeros{left: length, ctx: ctx, closed: closed}, nil
				},
			},
		}, nil
	}, &fs.Meta{Public: true}))
	require.NoError(t, resources.Init())
	return rr.NewRestfulResolver(&rr.ResolverConfig{
		ResourceManager: resources, Logger: logger.CreateMockLogger(true),
	}), opened, closed
}

// The server of the app and the one of a caller must not read a file into memory.
func TestContentIsStreamed(t *testing.T) {
	const size = 256 << 20
	resolver, opened, closed := newContentResolver(t, size, nil)
	handler, err := resolver.HTTPAdaptor()
	require.NoError(t, err)
	adaptor := httptest.NewServer(handler)
	defer adaptor.Close()
	address, _ := listen(t, resolver.Server())

	for name, url := range map[string]string{"server": "http://" + address, "adaptor": adaptor.URL} {
		t.Run(name, func(t *testing.T) {
			opened.Store(0)
			closed.Store(0)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			resp, err := http.Get(url + "/content")
			require.NoError(t, err)
			n, err := io.Copy(io.Discard, resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			runtime.ReadMemStats(&after)
			assert.Equal(t, int64(size), n)
			assert.Equal(t, int64(size), resp.ContentLength)
			assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(size/8))
			require.Eventually(t, func() bool { return closed.Load() == 1 }, 5*time.Second, 5*time.Millisecond)

			resp, err = http.Head(url + "/content")
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, int64(size), resp.ContentLength)
			assert.Equal(t, int32(1), opened.Load(), "the file is not opened for HEAD")

			// A client that goes away must not leave the file open.
			resp, err = http.Get(url + "/content")
			require.NoError(t, err)
			_, err = io.CopyN(io.Discard, resp.Body, 1024)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Eventually(t, func() bool { return closed.Load() == 2 }, 10*time.Second, 5*time.Millisecond)
		})
	}
}

func TestContentCannotBeOpened(t *testing.T) {
	for _, tt := range []struct {
		err    error
		status int
	}{
		{errors.New("get https://internal.store/bucket: refused"), http.StatusInternalServerError},
		{iofs.ErrNotExist, http.StatusNotFound},
	} {
		resolver, _, _ := newContentResolver(t, 10, tt.err)
		req := httptest.NewRequest(http.MethodGet, "/content", nil)
		req.Header.Set("Range", "bytes=0-1")
		resp, err := resolver.Server().Test(req)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, tt.status, resp.StatusCode)
		assert.NotContains(t, string(body), "internal.store")
		assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
		assert.Empty(t, resp.Header.Get("Content-Range"))
		assert.Empty(t, resp.Header.Get("ETag"))
	}
}

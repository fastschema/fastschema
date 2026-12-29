package restfulresolver_test

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	rr "github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newLimitResolver has a resource at /size that returns the size of the body, and one at
// /upload that returns the size of the first file.
func newLimitResolver(t *testing.T, limit int) *rr.RestfulResolver {
	t.Helper()
	size := func(c fs.Context, _ any) (int, error) {
		body, err := c.Body()
		return len(body), err
	}
	resources := fs.NewResourcesManager()
	resources.Add(
		fs.NewResource("size", size, &fs.Meta{Get: "/size", Post: "/size", Delete: "/size", Public: true}),
		fs.Post("upload", func(c fs.Context, _ any) (uint64, error) {
			files, err := c.Files()
			if err != nil {
				return 0, err
			}
			defer files[0].Close()
			return files[0].Size, nil
		}, &fs.Meta{Public: true}),
	)
	require.NoError(t, resources.Init())

	return rr.NewRestfulResolver(&rr.ResolverConfig{
		ResourceManager: resources, MaxRequestBodySize: limit, Logger: logger.CreateMockLogger(true),
	})
}

func newLimitHandler(t *testing.T, limit int) http.HandlerFunc {
	t.Helper()
	return utils.Must(newLimitResolver(t, limit).HTTPAdaptor())
}

// countingBody has data without an end. It counts what is read.
type countingBody struct{ read int64 }

func (b *countingBody) Read(p []byte) (int, error) {
	b.read += int64(len(p))
	return len(p), nil
}

func (b *countingBody) Close() error { return nil }

func TestHTTPAdaptorReadsUpToTheLimit(t *testing.T) {
	handler := newLimitHandler(t, testBodyLimit)
	const size = 256 * 1024 * 1024
	for name, tt := range map[string]struct{ length, maxRead int64 }{
		"known length":   {testBodyLimit + 1, 0},
		"large length":   {size, 0},
		"unknown length": {-1, testBodyLimit + 1},
	} {
		t.Run(name, func(t *testing.T) {
			body := &countingBody{}
			req := httptest.NewRequest(http.MethodPost, "/size", nil)
			req.Body = struct {
				io.Reader
				io.Closer
			}{io.LimitReader(body, size), body}
			req.ContentLength = tt.length
			resp := httptest.NewRecorder()

			before, after := runtime.MemStats{}, runtime.MemStats{}
			runtime.ReadMemStats(&before)
			handler(resp, req)
			runtime.ReadMemStats(&after)

			assert.LessOrEqual(t, body.read, tt.maxRead)
			assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(4*1024*1024))
			assert.Equal(t, http.StatusRequestEntityTooLarge, resp.Code)
			assert.Equal(t, "application/json", resp.Header().Get("Content-Type"))
			assert.JSONEq(t, fmt.Sprintf(
				`{"error": {"code": "413", "message": "The request body has more than %d bytes"}}`, testBodyLimit,
			), resp.Body.String())
		})
	}
}

// refusedHead sends a request without its data and returns the status of the answer. The
// server refuses it because of the size, and the data would only disturb the answer.
func refusedHead(t *testing.T, address, method string, size int, chunked bool) int {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
	length := fmt.Sprintf("Content-Length: %d\r\n\r\n", size)
	if chunked {
		length = fmt.Sprintf("Transfer-Encoding: chunked\r\n\r\n%x\r\n", size)
	}
	_, err = io.WriteString(conn, method+" /size HTTP/1.1\r\nHost: localhost\r\n"+length)
	require.NoError(t, err)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	closeResponse(t, resp)

	return resp.StatusCode
}

// Both ways to serve an app accept the same requests.
func TestHTTPAdaptorHasTheLimitOfTheServer(t *testing.T) {
	const defaultLimit = 4 * 1024 * 1024
	for config, limit := range map[int]int{testBodyLimit: testBodyLimit, 0: defaultLimit, -1: defaultLimit} {
		own := newLimitResolver(t, config).Server()
		address, _ := listen(t, own)
		t.Cleanup(func() { assert.NoError(t, own.Shutdown()) })
		http1 := httptest.NewServer(newLimitHandler(t, config))
		t.Cleanup(http1.Close)
		http2 := httptest.NewUnstartedServer(newLimitHandler(t, config))
		http2.EnableHTTP2 = true
		http2.StartTLS()
		t.Cleanup(http2.Close)
		http1.Client().Transport.(*http.Transport).ExpectContinueTimeout = 10 * time.Second

		for name, server := range map[string]struct {
			url    string
			client *http.Client
			major  int
		}{
			"own server": {"http://" + address, &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}, 1},
			"HTTP/1":     {http1.URL, http1.Client(), 1},
			"HTTP/2":     {http2.URL, http2.Client(), 2},
		} {
			for size, status := range map[int]int{0: 200, limit: 200, limit + 1: 413} {
				for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
					for _, length := range []int64{int64(size), -1} {
						t.Run(fmt.Sprintf("%s limit %d %s size %d length %d", name, config, method, size, length), func(t *testing.T) {
							if name == "own server" && size > limit {
								assert.Equal(t, status, refusedHead(t, address, method, size, length < 0))
								return
							}

							req, err := http.NewRequest(method, server.url+"/size", bytes.NewReader(make([]byte, size)))
							require.NoError(t, err)
							req.ContentLength = length
							if name == "HTTP/1" && size > limit {
								req.Header.Set("Expect", "100-continue")
							}
							resp, err := server.client.Do(req)
							require.NoError(t, err)
							defer closeResponse(t, resp)
							assert.Equal(t, server.major, resp.ProtoMajor)
							body := utils.Must(utils.ReadCloserToString(resp.Body))
							assert.Equal(t, status, resp.StatusCode, "%.200s", body)
							if status == http.StatusOK {
								assert.JSONEq(t, fmt.Sprintf(`{"data": %d}`, size), body)
							}
						})
					}
				}
			}
		}
	}
}

func TestHTTPAdaptorUploadLimit(t *testing.T) {
	handler := newLimitHandler(t, testBodyLimit)
	_, empty := formBody(t, "")
	largest := (testBodyLimit - len(empty)) / 2 // The name is in the form twice.
	for size, status := range map[int]int{10: 200, largest: 200, largest + 1: 413} {
		contentType, form := formBody(t, strings.Repeat("a", size))
		req := httptest.NewRequest(http.MethodPost, "/upload", bytes.NewReader(form))
		req.Header.Set("Content-Type", contentType)
		resp := httptest.NewRecorder()
		handler(resp, req)
		assert.Equal(t, status, resp.Code, resp.Body.String())
		if status == http.StatusOK {
			assert.JSONEq(t, fmt.Sprintf(`{"data": %d}`, size), resp.Body.String())
		}
	}
}

func TestHTTPAdaptorLimitOfTheCaller(t *testing.T) {
	handler := http.MaxBytesHandler(newLimitHandler(t, testBodyLimit), 100)
	for size, status := range map[int]int{100: 200, 101: 413, testBodyLimit + 1: 413} {
		for _, length := range []int64{int64(size), -1} {
			req := httptest.NewRequest(http.MethodPost, "/size", bytes.NewReader(make([]byte, size)))
			req.ContentLength = length
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			assert.Equal(t, status, resp.Code, "%d %d", size, length)
			if size == 101 {
				assert.Contains(t, resp.Body.String(), "more than 100 bytes")
			}
		}
	}
}

func TestHTTPAdaptorBrokenBody(t *testing.T) {
	body := io.MultiReader(strings.NewReader("a"), errReader{})
	resp := httptest.NewRecorder()
	newLimitHandler(t, testBodyLimit)(resp, httptest.NewRequest(http.MethodPost, "/size", body))
	assert.Equal(t, http.StatusInternalServerError, resp.Code)
	assert.Equal(t, "Internal Server Error\n", resp.Body.String())
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("the client is gone") }

// The rest of a body that is too large must not be read as the next request.
func TestHTTPAdaptorConnectionAfterTheLimit(t *testing.T) {
	const next = "GET /size HTTP/1.1\r\nHost: localhost\r\n\r\n"
	server := httptest.NewServer(newLimitHandler(t, 100))
	t.Cleanup(server.Close)
	rest := strings.Repeat(next, 10)
	for name, request := range map[string]string{
		"length":  fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(rest), rest),
		"chunked": fmt.Sprintf("Transfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n\r\n", len(rest), rest),
	} {
		t.Run(name, func(t *testing.T) {
			conn, err := net.Dial("tcp", server.Listener.Addr().String())
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
			_, err = io.WriteString(conn, "POST /size HTTP/1.1\r\nHost: localhost\r\n"+request+next)
			require.NoError(t, err)

			reader := bufio.NewReader(conn)
			statuses := []int{}
			for {
				resp, err := http.ReadResponse(reader, nil)
				if err != nil {
					break
				}
				_, err = io.Copy(io.Discard, resp.Body)
				require.NoError(t, err)
				statuses = append(statuses, resp.StatusCode)
				if resp.Close || len(statuses) == 2 {
					break
				}
			}
			require.NotEmpty(t, statuses)
			assert.Equal(t, http.StatusRequestEntityTooLarge, statuses[0])
			if len(statuses) == 2 {
				assert.Equal(t, http.StatusOK, statuses[1])
				require.NoError(t, conn.SetDeadline(time.Now().Add(200*time.Millisecond)))
				_, err := reader.ReadByte()
				assert.Error(t, err, "there are only two requests")
			}
		})
	}
}

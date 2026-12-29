package restfulresolver_test

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	rr "github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
)

const testBodyLimit = 64 * 1024

var bodyEncoders = map[string]func([]byte) []byte{
	"gzip":    func(b []byte) []byte { return fasthttp.AppendGzipBytes(nil, b) },
	"br":      func(b []byte) []byte { return fasthttp.AppendBrotliBytes(nil, b) },
	"deflate": func(b []byte) []byte { return fasthttp.AppendDeflateBytes(nil, b) },
}

type bodyInput struct {
	Name string `json:"name" form:"name"`
}

// bodyReaders are all methods of the context that read the body. They return the
// name of the input.
var bodyReaders = map[string]func(c fs.Context) (string, error){
	"body": func(c fs.Context) (string, error) {
		body, err := c.Body()
		if err != nil {
			return "", err
		}
		return strings.TrimSuffix(strings.TrimPrefix(string(body), `{"name":"`), `"}`), nil
	},
	"payload": func(c fs.Context) (string, error) {
		payload, err := c.Payload()
		if err != nil {
			return "", err
		}
		return payload.GetString("name"), nil
	},
	"bind": func(c fs.Context) (string, error) {
		input := bodyInput{}
		err := c.Bind(&input)
		return input.Name, err
	},
	"body parser": func(c fs.Context) (string, error) {
		input := bodyInput{}
		err := c.BodyParser(&input)
		return input.Name, err
	},
}

var formReaders = map[string]func(c fs.Context) (string, error){
	"body parser": bodyReaders["body parser"],
	"files": func(c fs.Context) (string, error) {
		files, err := c.Files()
		if err != nil {
			return "", err
		}
		defer files[0].Close()
		content, err := io.ReadAll(files[0].Reader)
		return string(content), err
	},
	"form value": func(c fs.Context) (string, error) {
		return c.FormValue("name", "default"), nil
	},
}

func jsonBody(name string) []byte {
	return []byte(`{"name":"` + name + `"}`)
}

func formBody(t *testing.T, name string) (contentType string, body []byte) {
	t.Helper()
	buffer := &bytes.Buffer{}
	form := multipart.NewWriter(buffer)
	require.NoError(t, form.WriteField("name", name))
	_, err := io.WriteString(utils.Must(form.CreateFormFile("file", "a.txt")), name)
	require.NoError(t, err)
	require.NoError(t, form.Close())
	return form.FormDataContentType(), buffer.Bytes()
}

// sendBody returns the status, the response and the memory that was allocated.
func sendBody(
	t *testing.T, read func(c fs.Context) (string, error), contentType string, encodings []string, body []byte,
) (status int, response string, allocated uint64) {
	t.Helper()
	server := rr.New(rr.Config{MaxRequestBodySize: testBodyLimit, Logger: logger.CreateMockLogger(true)})
	server.Post("/test", func(c *rr.Context) error {
		name, err := read(c)
		if err != nil {
			return err
		}
		return c.Send([]byte(name))
	})

	req := httptest.NewRequest(http.MethodPost, "/test", bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	for _, encoding := range encodings {
		req.Header.Add("Content-Encoding", encoding)
	}

	before, after := runtime.MemStats{}, runtime.MemStats{}
	runtime.ReadMemStats(&before)
	resp, err := server.Test(req)
	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	defer closeResponse(t, resp)

	return resp.StatusCode, utils.Must(utils.ReadCloserToString(resp.Body)), after.TotalAlloc - before.TotalAlloc
}

func TestCompressedBody(t *testing.T) {
	for encoding, encode := range bodyEncoders {
		for name, read := range bodyReaders {
			t.Run(encoding+" "+name, func(t *testing.T) {
				status, response, _ := sendBody(t, read, "application/json", []string{encoding}, encode(jsonBody("test")))
				assert.Equal(t, http.StatusOK, status, response)
				assert.Equal(t, "test", response)
			})
		}
	}

	contentType, form := formBody(t, "test")
	for name, read := range formReaders {
		t.Run("form "+name, func(t *testing.T) {
			status, response, _ := sendBody(t, read, contentType, []string{"gzip"}, bodyEncoders["gzip"](form))
			assert.Equal(t, http.StatusOK, status, response)
			assert.Equal(t, "test", response)
		})
	}
}

func TestCompressedBodyLimit(t *testing.T) {
	const size = 64 * 1024 * 1024
	// Decoders and buffers that grow need some memory, but not that of the data.
	const maxAllocated = size / 4

	large := jsonBody(strings.Repeat("a", size))
	for encoding, encode := range bodyEncoders {
		body := encode(large)
		if len(body) > testBodyLimit {
			body = encode(body)
			encoding += ", " + encoding
		}
		require.LessOrEqual(t, len(body), testBodyLimit)
		for name, read := range bodyReaders {
			t.Run(encoding+" "+name, func(t *testing.T) {
				status, response, allocated := sendBody(t, read, "application/json", []string{encoding}, body)
				assert.Equal(t, http.StatusRequestEntityTooLarge, status)
				assert.Less(t, len(response), 200)
				assert.Less(t, allocated, uint64(maxAllocated))
			})
		}
	}

	contentType, form := formBody(t, strings.Repeat("a", size/8))
	form = bodyEncoders["gzip"](form)
	require.LessOrEqual(t, len(form), testBodyLimit)
	for name, read := range formReaders {
		t.Run("form "+name, func(t *testing.T) {
			status, response, allocated := sendBody(t, read, contentType, []string{"gzip"}, form)
			if name == "form value" {
				assert.Equal(t, "default", response)
			} else {
				assert.Equal(t, http.StatusRequestEntityTooLarge, status)
			}
			assert.Less(t, allocated, uint64(maxAllocated))
		})
	}
}

func TestCompressedBodyLimitIsExact(t *testing.T) {
	const overhead = len(`{"name":""}`)
	for encoding, encode := range bodyEncoders {
		t.Run(encoding, func(t *testing.T) {
			body := encode(jsonBody(strings.Repeat("a", testBodyLimit-overhead)))
			status, _, _ := sendBody(t, bodyReaders["bind"], "application/json", []string{encoding}, body)
			assert.Equal(t, http.StatusOK, status)

			body = encode(jsonBody(strings.Repeat("a", testBodyLimit-overhead+1)))
			status, _, _ = sendBody(t, bodyReaders["bind"], "application/json", []string{encoding}, body)
			assert.Equal(t, http.StatusRequestEntityTooLarge, status)
		})
	}
}

func TestBodyEncodings(t *testing.T) {
	plain := jsonBody("test")
	gzip, br := bodyEncoders["gzip"], bodyEncoders["br"]
	repeat := func(count int) []byte {
		body := plain
		for range count {
			body = gzip(body)
		}
		return body
	}

	for _, tt := range []struct {
		name      string
		encodings []string
		body      []byte
		status    int
	}{
		{"upper case", []string{"GZIP"}, gzip(plain), 200},
		{"identity", []string{"identity"}, plain, 200},
		{"unknown name for plain data", []string{"utf-8"}, plain, 200},
		// The first encoding of the header is decoded first.
		{"two in one header", []string{"gzip, br"}, gzip(br(plain)), 200},
		{"two headers", []string{"gzip", "br"}, gzip(br(plain)), 200},
		{"with identity", []string{"identity, gzip"}, gzip(plain), 200},
		{"most layers", []string{strings.Repeat("gzip,", 4) + "gzip"}, repeat(5), 200},
		{"too many layers", []string{strings.Repeat("gzip,", 5) + "gzip"}, repeat(6), 415},
		{"unknown in a list", []string{"gzip, other"}, gzip(plain), 415},
		{"unknown in another header", []string{"other", "gzip"}, gzip(plain), 415},
		{"invalid data", []string{"gzip"}, plain, 400},
		{"incomplete data", []string{"gzip"}, gzip(plain)[:15], 400},
	} {
		for name, read := range bodyReaders {
			t.Run(tt.name+" "+name, func(t *testing.T) {
				status, response, _ := sendBody(t, read, "application/json", tt.encodings, tt.body)
				assert.Equal(t, tt.status, status, response)
				if tt.status == http.StatusOK {
					assert.Equal(t, "test", response)
				}
			})
		}
	}
}

// Every read of a request has the same result.
func TestCompressedBodyIsReadAgain(t *testing.T) {
	read := func(c fs.Context) (string, error) {
		for name, read := range bodyReaders {
			value, err := read(c)
			assert.NoError(t, err, name)
			assert.Equal(t, "test", value, name)
		}
		return "", nil
	}
	status, _, _ := sendBody(t, read, "application/json", []string{"gzip"}, bodyEncoders["gzip"](jsonBody("test")))
	assert.Equal(t, http.StatusOK, status)
}

func TestCompressedBodyRejectsExpr(t *testing.T) {
	body := bodyEncoders["gzip"]([]byte(`{"name": "a", "$expr": {"name": "b"}}`))
	for _, name := range []string{"payload", "bind", "body parser"} {
		status, _, _ := sendBody(t, bodyReaders[name], "application/json", []string{"gzip"}, body)
		assert.Equal(t, http.StatusBadRequest, status, name)
	}
}

// A resource with an input answers with the status of the error.
func TestCompressedBodyLimitOfResource(t *testing.T) {
	resources := fs.NewResourcesManager()
	resources.Add(fs.Post("test", func(_ fs.Context, input *bodyInput) (string, error) {
		return input.Name, nil
	}, &fs.Meta{Public: true}))
	require.NoError(t, resources.Init())
	handler, err := rr.NewRestfulResolver(&rr.ResolverConfig{
		ResourceManager:    resources,
		MaxRequestBodySize: testBodyLimit,
		Logger:             logger.CreateMockLogger(true),
	}).HTTPAdaptor()
	require.NoError(t, err)

	for size, status := range map[int]int{10: http.StatusOK, 2 * testBodyLimit: http.StatusRequestEntityTooLarge} {
		body := bodyEncoders["gzip"](jsonBody(strings.Repeat("a", size)))
		req := httptest.NewRequest(http.MethodPost, "/test", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Content-Encoding", "gzip")
		resp := httptest.NewRecorder()
		handler(resp, req)
		assert.Equal(t, status, resp.Code, resp.Body.String())
	}
}

package rclonefs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	rclonefs "github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/fs/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeS3 is a small S3 server for one bucket with the path style.
type fakeS3 struct {
	mu       sync.Mutex
	bucket   bool
	objects  map[string][]byte
	headers  map[string]http.Header
	parts    map[string][]byte
	requests []string
	// intercept can answer a request instead of the server.
	intercept func(w http.ResponseWriter, r *http.Request) bool
}

func (s *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	query, key := r.URL.Query(), strings.TrimPrefix(r.URL.Path, "/bucket/")
	s.requests = append(s.requests, r.Method+" "+r.URL.RequestURI())

	switch {
	case s.intercept != nil && s.intercept(w, r):
	case r.URL.Path == "/bucket":
		s.bucket = true
	case !s.bucket:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `<Error><Code>NoSuchBucket</Code><Message>No bucket</Message></Error>`)
	case query.Has("uploads"):
		s.parts, s.headers[key] = map[string][]byte{}, r.Header
		_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>id+1</UploadId></InitiateMultipartUploadResult>`)
	case query.Has("partNumber"):
		s.parts[query.Get("partNumber")] = body
		w.Header().Set("ETag", `"`+query.Get("partNumber")+`"`)
	case r.Method == http.MethodPost:
		for number := 1; number <= len(s.parts); number++ {
			s.objects[key] = append(s.objects[key], s.parts[fmt.Sprint(number)]...)
		}
		_, _ = io.WriteString(w, `<CompleteMultipartUploadResult/>`)
	case r.Method == http.MethodPut:
		s.objects[key], s.headers[key] = body, r.Header
	case r.Method == http.MethodDelete:
		if !query.Has("uploadId") {
			delete(s.objects, key)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		content, ok := s.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		for _, name := range []string{"Content-Type", "X-Amz-Meta-Mtime"} {
			w.Header().Set(name, s.headers[key].Get(name))
		}
		http.ServeContent(w, r, "", time.Unix(1000, 0), bytes.NewReader(content))
	}
}

func newFakeS3(t *testing.T, change func(*RcloneS3Config)) (*fakeS3, *RcloneS3) {
	t.Helper()
	fake := &fakeS3{objects: map[string][]byte{}, headers: map[string]http.Header{}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	config := &RcloneS3Config{
		Name: "s3", Root: "root", Provider: "Other", Bucket: "bucket", Endpoint: server.URL,
		AccessKeyID: "key", SecretAccessKey: "secret", ACL: "private",
	}
	if change != nil {
		change(config)
	}
	disk, err := NewS3(config)
	require.NoError(t, err)

	return fake, disk.(*RcloneS3)
}

func putS3(disk *RcloneS3, name string, size int) error {
	_, err := disk.PutReader(context.Background(), bytes.NewReader(make([]byte, size)), uint64(size), "", name)
	return err
}

func TestS3Objects(t *testing.T) {
	ctx := context.Background()
	fake, disk := newFakeS3(t, nil)
	const small, big = 10, 5<<20 + 1
	for name, size := range map[string]int{"a b+ü.txt": small, "big.bin": big, "empty.txt": 0} {
		require.NoError(t, putS3(disk, name, size))
		assert.Len(t, fake.objects["root/"+name], size)
		assert.Equal(t, "private", fake.headers["root/"+name].Get("X-Amz-Acl"))
		assert.Contains(t, fake.headers["root/"+name].Get("Authorization"), "AWS4-HMAC-SHA256 Credential=key/")

		object, err := disk.NewObject(ctx, name)
		require.NoError(t, err)
		assert.Equal(t, int64(size), object.Size())
		assert.WithinDuration(t, time.Now(), object.ModTime(ctx), time.Minute)
	}
	assert.Contains(t, fake.requests, "PUT /bucket/root/a%20b%2B%C3%BC.txt")
	assert.Contains(t, fake.requests, "PUT /bucket/root/big.bin?partNumber=2&uploadId=id%2B1")

	stored, err := disk.NewObject(ctx, "a b+ü.txt")
	require.NoError(t, err)
	assert.Equal(t, "text/plain; charset=utf-8", rclonefs.MimeType(ctx, stored))
	source := object.NewStaticObjectInfo("other", time.Unix(5, 6000), 6, true, nil, nil)
	require.NoError(t, stored.Update(ctx, strings.NewReader("update"), source))
	assert.Equal(t, "a b+ü.txt", stored.Remote())
	assert.Equal(t, int64(6), stored.Size())
	assert.Error(t, stored.Update(ctx, strings.NewReader(""), source))

	reader, err := stored.Open(ctx, &rclonefs.RangeOption{Start: 2, End: 3})
	require.NoError(t, err)
	content, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	assert.Equal(t, "da", string(content))

	stored, err = disk.NewObject(ctx, "a b+ü.txt")
	require.NoError(t, err)
	assert.Equal(t, time.Unix(5, 6000).UnixMicro(), stored.ModTime(ctx).UnixMicro())
	delete(fake.headers["root/a b+ü.txt"], "X-Amz-Meta-Mtime")
	stored, err = disk.NewObject(ctx, "a b+ü.txt")
	require.NoError(t, err)
	assert.Equal(t, int64(1000), stored.ModTime(ctx).Unix())

	require.NoError(t, disk.Delete(ctx, "a b+ü.txt"))
	_, err = disk.NewObject(ctx, "a b+ü.txt")
	assert.ErrorIs(t, err, rclonefs.ErrorObjectNotFound)
	_, err = stored.Open(ctx)
	assert.Error(t, err)
}

func TestS3FsInfo(t *testing.T) {
	ctx := context.Background()
	_, disk := newFakeS3(t, nil)
	f := disk.Fs
	assert.Equal(t, "s3", f.Name())
	assert.Equal(t, "bucket/root", f.Root())
	assert.Equal(t, "S3 bucket bucket/root", f.String())
	assert.Equal(t, time.Nanosecond, f.Precision())
	assert.Equal(t, 0, f.Hashes().Count())
	assert.True(t, f.Features().BucketBased)
	_, err := f.List(ctx, "")
	assert.Error(t, err)
	assert.Error(t, f.Rmdir(ctx, ""))
	require.NoError(t, f.Mkdir(ctx, ""))

	require.NoError(t, putS3(disk, "a.txt", 1))
	object, err := f.NewObject(ctx, "a.txt")
	require.NoError(t, err)
	assert.Equal(t, "a.txt", object.String())
	assert.Equal(t, f, object.Fs())
	assert.True(t, object.Storable())
	assert.Error(t, object.SetModTime(ctx, time.Now()))
	_, err = object.Hash(ctx, hash.MD5)
	assert.ErrorIs(t, err, hash.ErrUnsupported)
}

func TestS3Providers(t *testing.T) {
	fake, disk := newFakeS3(t, func(config *RcloneS3Config) { config.Provider = "Fastly"; config.ForcePathStyle = true })
	require.NoError(t, putS3(disk, "big.bin", 11<<20))
	assert.Len(t, fake.objects["root/big.bin"], 11<<20)
	assert.NotContains(t, strings.Join(fake.requests, " "), "uploads")
	assert.Empty(t, fake.headers["root/big.bin"].Get("Content-Md5"))

	size := func(provider string, fileSize int64) int64 {
		client, err := newS3Client(&RcloneS3Config{Provider: provider, Bucket: "bucket"}, false)
		require.NoError(t, err)
		return client.partSize(5<<20, fileSize)
	}
	assert.Equal(t, int64(5<<20), size("AWS", -1))
	assert.Equal(t, int64(5<<20), size("AWS", 10000*5<<20))
	assert.Equal(t, int64(5<<20+1), size("AWS", 10000*5<<20+1))
	assert.Equal(t, int64(5<<20+1), size("Scaleway", 1000*5<<20+1))
	assert.Equal(t, int64(64<<20), size("Storj", 1))
}

func TestS3URL(t *testing.T) {
	for _, test := range []struct {
		provider, bucket, region, endpoint string
		pathStyle                          bool
		expected                           string
	}{
		{"AWS", "bucket", "eu-west-1", "", true, "https://bucket.s3.eu-west-1.amazonaws.com/k"},
		{"AWS", "my.bucket", "", "", false, "https://s3.us-east-1.amazonaws.com/my.bucket/k"},
		{"AWS", "bucket", "cn-north-1", "", false, "https://bucket.s3.cn-north-1.amazonaws.com.cn/k"},
		{"Cloudflare", "bucket", "auto", "id.r2.example.com", true, "https://id.r2.example.com/bucket/k"},
		{"Other", "bucket", "", "https://s3.example.com/", false, "https://bucket.s3.example.com/k"},
		{"Other", "bucket", "", "https://example.com/storage/v1/s3", true, "https://example.com/storage/v1/s3/bucket/k"},
		{"Unknown", "Bucket_1", "", "http://s3.example.com", false, "http://s3.example.com/Bucket_1/k"},
		{"Other", "bucket", "", "http://127.0.0.1:9000", false, "http://127.0.0.1:9000/bucket/k"},
		{"Other", "bucket", "", "http://[::1]", false, "http://[::1]/bucket/k"},
	} {
		client, err := newS3Client(&RcloneS3Config{
			Provider: test.provider, Bucket: test.bucket, Region: test.region, Endpoint: test.endpoint,
		}, test.pathStyle)
		require.NoError(t, err)
		assert.Equal(t, test.expected, client.url(client.region, "k").String())
	}

	for _, config := range []*RcloneS3Config{
		{AccessKeyID: "key"}, {SecretAccessKey: "secret"}, {Endpoint: "http://a b"},
	} {
		_, err := NewS3(config)
		assert.Error(t, err)
	}
}

func TestS3Signatures(t *testing.T) {
	fake, disk := newFakeS3(t, func(config *RcloneS3Config) { config.AccessKeyID, config.SecretAccessKey = "", "" })
	require.NoError(t, putS3(disk, "a.txt", 1))
	assert.Empty(t, fake.headers["root/a.txt"].Get("Authorization"))

	fake, disk = newFakeS3(t, func(config *RcloneS3Config) { config.Region = "other-v2-signature" })
	require.NoError(t, putS3(disk, "a.txt", 1))
	assert.Regexp(t, "^AWS key:.{28}$", fake.headers["root/a.txt"].Get("Authorization"))

	// The bucket is a part of the signed text, even if it is in the host name.
	authorizations := map[string]bool{}
	for _, target := range []string{"http://example.com/bucket/k", "http://bucket.example.com/k"} {
		client, err := newS3Client(&RcloneS3Config{Bucket: "bucket", AccessKeyID: "key", SecretAccessKey: "secret"}, false)
		require.NoError(t, err)
		request := httptest.NewRequest(http.MethodPost, target+"?uploads=&uploadId=1&other=2", nil)
		request.Header.Set("X-Amz-Acl", "private")
		client.signV2(request, "Thu, 01 Jan 2026 00:00:00 GMT")
		authorizations[request.Header.Get("Authorization")] = true
	}
	assert.Len(t, authorizations, 1)
}

func TestS3CreateBucket(t *testing.T) {
	answer := func(status int, code string) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/bucket" {
				return false
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "<Error><Code>"+code+"</Code></Error>")
			return true
		}
	}

	fake, disk := newFakeS3(t, nil)
	require.NoError(t, putS3(disk, "a.txt", 1))
	require.NoError(t, putS3(disk, "b.txt", 1))
	assert.Equal(t, []string{"PUT /bucket/root/a.txt", "PUT /bucket", "PUT /bucket/root/a.txt", "PUT /bucket/root/b.txt"}, fake.requests)

	fake, disk = newFakeS3(t, nil)
	fake.intercept = answer(http.StatusForbidden, "AccessDenied")
	err := putS3(disk, "a.txt", 1)
	assert.ErrorContains(t, err, "NoSuchBucket")
	assert.ErrorContains(t, err, "AccessDenied")

	fake.intercept = answer(http.StatusConflict, "BucketAlreadyOwnedByYou")
	assert.NoError(t, disk.Mkdir(context.Background(), ""))
}

func TestS3Retry(t *testing.T) {
	failures := 2
	fake, disk := newFakeS3(t, nil)
	fake.bucket = true
	fake.intercept = func(w http.ResponseWriter, _ *http.Request) bool {
		failures--
		if failures >= 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		return failures >= 0
	}
	require.NoError(t, putS3(disk, "a.txt", 3))
	assert.Len(t, fake.objects["root/a.txt"], 3)
	assert.Len(t, fake.requests, 3)

	failures = 100
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := disk.NewObject(ctx, "a.txt")
	assert.ErrorContains(t, err, "Service Unavailable (status 503)")
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestS3SwitchRegion(t *testing.T) {
	client, err := newS3Client(&RcloneS3Config{Provider: "AWS", Bucket: "bucket"}, false)
	require.NoError(t, err)
	hosts := []string{}
	client.http.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		response := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}
		if len(hosts) == 1 {
			response.StatusCode = http.StatusMovedPermanently
			response.Header.Set("X-Amz-Bucket-Region", "eu-west-1")
		}
		if r.Method == http.MethodPut && r.ContentLength == 0 {
			return nil, errors.New("the body with the region is missing")
		}
		return response, nil
	})
	_, err = client.do(context.Background(), s3Request{method: http.MethodHead, key: "k"}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"bucket.s3.us-east-1.amazonaws.com", "bucket.s3.eu-west-1.amazonaws.com"}, hosts)
	assert.NoError(t, client.createBucket(context.Background(), http.Header{}))
}

func TestS3FailedUploads(t *testing.T) {
	const big = 5<<20 + 1
	ctx := context.Background()
	for name, test := range map[string]struct {
		matches func(query url.Values, method string) bool
		status  int
		body    string
		aborted bool
	}{
		"no upload":      {func(q url.Values, _ string) bool { return q.Has("uploads") }, 403, "", false},
		"no id":          {func(q url.Values, _ string) bool { return q.Has("uploads") }, 200, "", false},
		"invalid answer": {func(q url.Values, _ string) bool { return q.Has("uploads") }, 200, "<a", false},
		"part":           {func(q url.Values, _ string) bool { return q.Get("partNumber") == "2" }, 403, "", true},
		"complete": {func(q url.Values, method string) bool {
			return method == http.MethodPost && q.Has("uploadId")
		}, 200, "<Error><Code>InternalError</Code></Error>", true},
	} {
		t.Run(name, func(t *testing.T) {
			fake, disk := newFakeS3(t, nil)
			fake.bucket = true
			fake.objects["root/big.bin"] = []byte("old")
			fake.intercept = func(w http.ResponseWriter, r *http.Request) bool {
				if !test.matches(r.URL.Query(), r.Method) {
					return false
				}
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
				return true
			}
			assert.Error(t, putS3(disk, "big.bin", big))
			assert.Equal(t, "old", string(fake.objects["root/big.bin"]))
			last := fake.requests[len(fake.requests)-1]
			assert.Equal(t, test.aborted, last == "DELETE /bucket/root/big.bin?uploadId=id%2B1", last)
		})
	}

	fake, disk := newFakeS3(t, nil)
	fake.bucket = true
	broken := io.MultiReader(bytes.NewReader(make([]byte, big)), errorReader{})
	for _, content := range []io.Reader{errorReader{}, broken, strings.NewReader("a"), bytes.NewReader(make([]byte, big))} {
		_, err := disk.PutReader(ctx, content, 2*big, "", "a.bin")
		assert.Error(t, err)
	}
	assert.Empty(t, fake.objects)
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, errors.New("broken") }

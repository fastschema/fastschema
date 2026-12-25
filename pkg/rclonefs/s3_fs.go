package rclonefs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	rclonefs "github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/hash"
)

// s3ModTimeHeader is where rclone keeps the modification time of an object.
const s3ModTimeHeader = "X-Amz-Meta-Mtime"

var errS3NotSupported = errors.New("the s3 disk does not support directories")

// s3Fs stores files on a server with the API of S3. The backend of rclone can do more,
// but adds the SDKs of AWS and IBM to the binary.
type s3Fs struct {
	client       *s3Client
	name         string
	root         string
	chunkSize    int64
	header       http.Header // for new objects
	bucketHeader http.Header // for a new bucket
}

func newS3Fs(config *RcloneS3Config, forcePathStyle bool) (*s3Fs, error) {
	client, err := newS3Client(config, forcePathStyle)
	if err != nil {
		return nil, err
	}

	f := &s3Fs{
		client:       client,
		name:         config.Name,
		root:         strings.Trim(config.Root, "/"),
		chunkSize:    int64(config.ChunkSize),
		header:       http.Header{},
		bucketHeader: http.Header{},
	}
	bucketACL := config.BucketACL
	if config.ACL != "" {
		f.header.Set("X-Amz-Acl", config.ACL)
		if bucketACL == "" {
			bucketACL = config.ACL
		}
	}
	if bucketACL != "" {
		f.bucketHeader.Set("X-Amz-Acl", bucketACL)
	}

	return f, nil
}

func (f *s3Fs) Name() string                 { return f.name }
func (f *s3Fs) Root() string                 { return path.Join(f.client.bucket, f.root) }
func (f *s3Fs) String() string               { return "S3 bucket " + f.Root() }
func (f *s3Fs) Precision() time.Duration     { return time.Nanosecond }
func (f *s3Fs) Hashes() hash.Set             { return hash.Set(hash.None) }
func (f *s3Fs) Features() *rclonefs.Features { return &rclonefs.Features{BucketBased: true} }

func (f *s3Fs) List(context.Context, string) (rclonefs.DirEntries, error) {
	return nil, errS3NotSupported
}

func (f *s3Fs) Rmdir(context.Context, string) error { return errS3NotSupported }

// Mkdir creates the bucket, because directories need no object.
func (f *s3Fs) Mkdir(ctx context.Context, _ string) error {
	return f.client.createBucket(ctx, f.bucketHeader)
}

func (f *s3Fs) key(remote string) string {
	return strings.TrimPrefix(path.Join(f.root, remote), "/")
}

func (f *s3Fs) Put(
	ctx context.Context, in io.Reader, src rclonefs.ObjectInfo, _ ...rclonefs.OpenOption,
) (rclonefs.Object, error) {
	object := &s3Object{
		fs: f, remote: src.Remote(), modTime: src.ModTime(ctx), mimeType: rclonefs.MimeType(ctx, src),
	}
	header := f.header.Clone()
	header.Set("Content-Type", object.mimeType)
	header.Set(s3ModTimeHeader, fmt.Sprintf("%d.%09d", object.modTime.Unix(), object.modTime.Nanosecond()))

	var err error
	object.size, err = f.client.put(ctx, f.key(object.remote), header, f.bucketHeader, in, src.Size(), f.chunkSize)
	if err != nil {
		return nil, err
	}

	return object, nil
}

func (f *s3Fs) NewObject(ctx context.Context, remote string) (rclonefs.Object, error) {
	response, err := f.client.send(ctx, s3Request{method: http.MethodHead, key: f.key(remote)})
	if err != nil {
		if s3Err, ok := errors.AsType[*s3Error](err); ok && s3Err.Status == http.StatusNotFound {
			return nil, rclonefs.ErrorObjectNotFound
		}

		return nil, err
	}
	_ = response.Body.Close()

	object := &s3Object{
		fs: f, remote: remote, size: response.ContentLength, mimeType: response.Header.Get("Content-Type"),
	}
	if seconds, err := strconv.ParseFloat(response.Header.Get(s3ModTimeHeader), 64); err == nil {
		object.modTime = time.UnixMicro(int64(seconds * 1e6))
	} else {
		object.modTime, _ = http.ParseTime(response.Header.Get("Last-Modified"))
	}

	return object, nil
}

type s3Object struct {
	fs       *s3Fs
	remote   string
	size     int64
	modTime  time.Time
	mimeType string
}

func (o *s3Object) Fs() rclonefs.Info                 { return o.fs }
func (o *s3Object) String() string                    { return o.remote }
func (o *s3Object) Remote() string                    { return o.remote }
func (o *s3Object) ModTime(context.Context) time.Time { return o.modTime }
func (o *s3Object) Size() int64                       { return o.size }
func (o *s3Object) Storable() bool                    { return true }
func (o *s3Object) MimeType(context.Context) string   { return o.mimeType }

func (o *s3Object) Hash(context.Context, hash.Type) (string, error) { return "", hash.ErrUnsupported }

func (o *s3Object) SetModTime(context.Context, time.Time) error {
	return rclonefs.ErrorCantSetModTime
}

func (o *s3Object) Open(ctx context.Context, options ...rclonefs.OpenOption) (io.ReadCloser, error) {
	rclonefs.FixRangeOption(options, o.size)
	header := http.Header{}
	for _, option := range options {
		if name, value := option.Header(); name != "" {
			header.Set(name, value)
		}
	}

	response, err := o.fs.client.send(ctx, s3Request{method: http.MethodGet, key: o.fs.key(o.remote), header: header})
	if err != nil {
		return nil, err
	}

	return response.Body, nil
}

func (o *s3Object) Update(
	ctx context.Context, in io.Reader, src rclonefs.ObjectInfo, options ...rclonefs.OpenOption,
) error {
	object, err := o.fs.Put(ctx, in, rclonefs.NewOverrideRemote(src, o.remote), options...)
	if err != nil {
		return err
	}
	if updated, ok := object.(*s3Object); ok {
		*o = *updated
	}

	return nil
}

func (o *s3Object) Remove(ctx context.Context) error {
	_, err := o.fs.client.do(ctx, s3Request{method: http.MethodDelete, key: o.fs.key(o.remote)}, nil)
	return err
}

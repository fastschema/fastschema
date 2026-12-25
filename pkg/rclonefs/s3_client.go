package rclonefs

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"  //nolint:gosec // the API wants it as a checksum
	"crypto/sha1" //nolint:gosec // for the old signature
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

const (
	s3MaxAttempts      = 5
	s3MaxParts         = 10000
	s3MaxResponseSize  = 1 << 20
	s3SignatureV2      = "other-v2-signature" // the region that selects the old signature
	s3DefaultRegion    = "us-east-1"
	s3RegionHeader     = "X-Amz-Bucket-Region"
	s3CleanupTimeout   = 30 * time.Second
	s3ResponseTimeout  = 5 * time.Minute
	s3FirstRetryDelay  = 200 * time.Millisecond
	s3MimeOctetStream  = "application/octet-stream"
	s3MimeXML          = "application/xml"
	s3CodeNoSuchBucket = "NoSuchBucket"
)

// s3Provider has what is special about an S3-compatible service.
type s3Provider struct {
	// virtualHost is set if the bucket is always a part of the host name. Others also
	// support it, but have the bucket in the path if ForcePathStyle is set.
	virtualHost bool
	// singleUpload is set if files can only be uploaded with one request.
	singleUpload bool
	minPartSize  int64
	maxParts     int64
}

// s3Providers has the same settings as rclone, as far as they matter for storing, reading
// and deleting files. Unknown providers use the settings of "Other".
var s3Providers = map[string]s3Provider{
	"Fastly":   {singleUpload: true},
	"Scaleway": {virtualHost: true, maxParts: 1000},
	"Storj":    {virtualHost: true, minPartSize: 64 << 20},

	"AWS": {virtualHost: true}, "Alibaba": {virtualHost: true}, "Cellar": {virtualHost: true},
	"Cubbit": {virtualHost: true}, "DigitalOcean": {virtualHost: true}, "Dreamhost": {virtualHost: true},
	"GCS": {virtualHost: true}, "Hetzner": {virtualHost: true}, "HuaweiOBS": {virtualHost: true},
	"ImpossibleCloud": {virtualHost: true}, "Intercolo": {virtualHost: true}, "Leviia": {virtualHost: true},
	"Linode": {virtualHost: true}, "LyveCloud": {virtualHost: true}, "Netease": {virtualHost: true},
	"OVHcloud": {virtualHost: true}, "Petabox": {virtualHost: true}, "Rabata": {virtualHost: true},
	"RackCorp": {virtualHost: true}, "RelAix": {virtualHost: true}, "Selectel": {virtualHost: true},
	"Servercore": {virtualHost: true}, "Synology": {virtualHost: true}, "TencentCOS": {virtualHost: true},
	"US3": {virtualHost: true}, "Wasabi": {virtualHost: true}, "Zata": {virtualHost: true},
}

// s3HostBucket matches the buckets that can be a part of a host name. Certificates of
// servers are not valid for names with another dot.
var s3HostBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

// awsDomains has the domains of AWS regions that do not use amazonaws.com, by prefix.
var awsDomains = map[string]string{
	"cn-":      "amazonaws.com.cn",
	"eusc-":    "amazonaws.eu",
	"us-iso-":  "c2s.ic.gov",
	"us-isob-": "sc2s.sgov.gov",
	"eu-isoe-": "cloud.adc-e.uk",
	"us-isof-": "csp.hci.ic.gov",
}

// s3Error is an error response of the server.
type s3Error struct {
	Status  int    `xml:"-"`
	Code    string `xml:"Code"`
	Message string `xml:"Message"`

	region string
}

func (e *s3Error) Error() string {
	text := strings.TrimSpace(e.Code + " " + e.Message)
	if text == "" {
		text = http.StatusText(e.Status)
	}

	return fmt.Sprintf("s3: %s (status %d)", text, e.Status)
}

func s3ErrorCode(err error) string {
	if s3Err, ok := errors.AsType[*s3Error](err); ok {
		return s3Err.Code
	}

	return ""
}

// s3Client sends requests for the objects of one bucket.
type s3Client struct {
	http      *http.Client
	signer    *v4.Signer
	bucket    string
	pathStyle bool
	accessKey string
	secretKey string
	provider  s3Provider

	mu       sync.RWMutex
	endpoint *url.URL // nil for the endpoint of AWS in the region
	region   string
}

func newS3Client(config *RcloneS3Config, forcePathStyle bool) (*s3Client, error) {
	switch {
	case config.AccessKeyID == "" && config.SecretAccessKey != "":
		return nil, errors.New("access_key_id not found")
	case config.AccessKeyID != "" && config.SecretAccessKey == "":
		return nil, errors.New("secret_access_key not found")
	}

	transport := http.DefaultTransport
	if original, ok := transport.(*http.Transport); ok {
		copied := original.Clone()
		copied.ResponseHeaderTimeout = s3ResponseTimeout
		copied.DisableCompression = true // objects are read as they are stored
		transport = copied
	}

	provider := s3Providers[config.Provider]
	client := &s3Client{
		http: &http.Client{
			Transport: transport,
			// The signature is only valid for the original host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		signer: v4.NewSigner(func(options *v4.SignerOptions) {
			options.DisableURIPathEscaping = true // S3 escapes paths once
		}),
		bucket:    config.Bucket,
		pathStyle: forcePathStyle && !provider.virtualHost,
		accessKey: config.AccessKeyID,
		secretKey: config.SecretAccessKey,
		provider:  provider,
		region:    config.Region,
	}
	if client.region == "" {
		client.region = s3DefaultRegion
	}

	if config.Endpoint != "" {
		endpoint := config.Endpoint
		if !strings.HasPrefix(endpoint, "http") {
			endpoint = "https://" + endpoint
		}
		parsed, err := url.Parse(endpoint)
		if err != nil {
			return nil, fmt.Errorf("invalid s3 endpoint: %w", err)
		}
		client.endpoint = parsed
	}

	return client, nil
}

// s3Request is a request that can be sent several times.
type s3Request struct {
	method string
	key    string // empty for the bucket
	query  url.Values
	header http.Header
	body   []byte
}

// send returns the successful response. The caller has to close its body.
func (c *s3Client) send(ctx context.Context, request s3Request) (*http.Response, error) {
	delay := s3FirstRetryDelay
	for attempt := 1; ; attempt++ {
		response, err := c.sendOnce(ctx, request)
		if err == nil {
			return response, nil
		}
		if attempt == s3MaxAttempts || ctx.Err() != nil {
			return nil, err
		}

		if s3Err, ok := errors.AsType[*s3Error](err); ok {
			if c.switchRegion(s3Err.region) {
				continue
			}
			if !slices.Contains([]int{429, 500, 502, 503, 504}, s3Err.Status) && s3Err.Code != "RequestTimeout" {
				return nil, err
			}
		}

		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(delay):
			delay *= 2
		}
	}
}

// switchRegion uses the region that AWS reports for the bucket, if another one is set.
func (c *s3Client) switchRegion(region string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.endpoint != nil || region == "" || region == c.region {
		return false
	}
	c.region = region

	return true
}

func (c *s3Client) sendOnce(ctx context.Context, request s3Request) (*http.Response, error) {
	c.mu.RLock()
	region := c.region
	c.mu.RUnlock()

	target := c.url(region, request.key)
	// Some servers only accept %20 for a space.
	target.RawQuery = strings.ReplaceAll(request.query.Encode(), "+", "%20")
	httpRequest, err := http.NewRequestWithContext(ctx, request.method, target.String(), bytes.NewReader(request.body))
	if err != nil {
		return nil, err
	}
	httpRequest.URL = target
	if request.header != nil {
		httpRequest.Header = request.header.Clone()
	}
	httpRequest.Header.Set("User-Agent", "fastschema")
	if err := c.sign(ctx, httpRequest, request.body, region); err != nil {
		return nil, err
	}

	response, err := c.http.Do(httpRequest)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < http.StatusMultipleChoices {
		return response, nil
	}

	defer func() { _ = response.Body.Close() }()
	s3Err := &s3Error{}
	// Not all responses have a body, for example those to HEAD requests.
	_ = xml.NewDecoder(io.LimitReader(response.Body, s3MaxResponseSize)).Decode(s3Err)
	s3Err.Status, s3Err.region = response.StatusCode, response.Header.Get(s3RegionHeader)

	return nil, s3Err
}

func (c *s3Client) url(region, key string) *url.URL {
	target := url.URL{Scheme: "https"}
	if c.endpoint != nil {
		target = url.URL{Scheme: c.endpoint.Scheme, Host: c.endpoint.Host, Path: strings.TrimRight(c.endpoint.Path, "/")}
	} else {
		domain := "amazonaws.com"
		for prefix, other := range awsDomains {
			if strings.HasPrefix(region, prefix) {
				domain = other
			}
		}
		target.Host = "s3." + region + "." + domain
	}

	if c.usePathStyle(target.Host) {
		target.Path += "/" + c.bucket
	} else {
		target.Host = c.bucket + "." + target.Host
	}
	if key != "" || target.Path == "" {
		target.Path += "/" + key
	}
	target.RawPath = escapeS3Path(target.Path)

	return &target
}

// usePathStyle returns whether the bucket is in the path instead of the host name.
func (c *s3Client) usePathStyle(host string) bool {
	if c.pathStyle || !s3HostBucket.MatchString(c.bucket) {
		return true
	}
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}

	return net.ParseIP(strings.Trim(host, "[]")) != nil
}

// escapeS3Path escapes all characters that AWS wants to be escaped, which are more than
// those that url.URL escapes.
func escapeS3Path(path string) string {
	var escaped strings.Builder
	for _, char := range []byte(path) {
		switch {
		case 'a' <= char && char <= 'z', 'A' <= char && char <= 'Z', '0' <= char && char <= '9',
			strings.IndexByte("/-._~", char) >= 0:
			escaped.WriteByte(char)
		default:
			fmt.Fprintf(&escaped, "%%%02X", char)
		}
	}

	return escaped.String()
}

func (c *s3Client) sign(ctx context.Context, request *http.Request, body []byte, region string) error {
	hash := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(hash[:])
	request.Header.Set("X-Amz-Content-Sha256", payloadHash)

	switch {
	case c.accessKey == "":
		return nil
	case region == s3SignatureV2:
		c.signV2(request, time.Now().UTC().Format(http.TimeFormat))
		return nil
	}

	return c.signer.SignHTTP(
		ctx, aws.Credentials{AccessKeyID: c.accessKey, SecretAccessKey: c.secretKey},
		request, payloadHash, "s3", region, time.Now(),
	)
}

// signV2 signs a request for old servers.
// https://docs.aws.amazon.com/AmazonS3/latest/userguide/RESTAuthentication.html
func (c *s3Client) signV2(request *http.Request, date string) {
	request.Header.Set("Date", date)

	content := []string{request.Method, request.Header.Get("Content-Md5"), request.Header.Get("Content-Type"), date}
	names := []string{}
	for name := range request.Header {
		if strings.HasPrefix(name, "X-Amz-") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		content = append(content, strings.ToLower(name)+":"+strings.Join(request.Header[name], ","))
	}

	resource := request.URL.EscapedPath()
	if strings.HasPrefix(request.URL.Host, c.bucket+".") {
		resource = "/" + c.bucket + resource
	}
	params := []string{}
	query := request.URL.Query()
	for _, name := range []string{"partNumber", "uploadId", "uploads"} {
		if value := query.Get(name); value != "" {
			params = append(params, name+"="+value)
		} else if query.Has(name) {
			params = append(params, name)
		}
	}
	if len(params) > 0 {
		resource += "?" + strings.Join(params, "&")
	}
	content = append(content, resource)

	signature := hmac.New(sha1.New, []byte(c.secretKey))
	signature.Write([]byte(strings.Join(content, "\n")))
	request.Header.Set("Authorization", "AWS "+c.accessKey+":"+base64.StdEncoding.EncodeToString(signature.Sum(nil)))
}

// do sends a request and decodes the response into result, if it is not nil.
func (c *s3Client) do(ctx context.Context, request s3Request, result any) (http.Header, error) {
	response, err := c.send(ctx, request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(response.Body, s3MaxResponseSize))
	if err != nil {
		return nil, err
	}
	if result == nil {
		return response.Header, nil
	}

	// Some servers send no body.
	if err := xml.Unmarshal(body, result); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("s3: invalid response: %w", err)
	}

	return response.Header, nil
}

// partSize returns how much of a file is uploaded with one request.
func (c *s3Client) partSize(chunkSize, fileSize int64) int64 {
	maxParts := int64(s3MaxParts)
	if c.provider.maxParts > 0 {
		maxParts = c.provider.maxParts
	}

	return max(chunkSize, c.provider.minPartSize, (fileSize+maxParts-1)/maxParts)
}

// put stores an object and returns its size. The bucket is created if it does not exist.
func (c *s3Client) put(
	ctx context.Context, key string, header, bucketHeader http.Header, content io.Reader, size, chunkSize int64,
) (int64, error) {
	partSize := c.partSize(chunkSize, size)

	// One byte more shows whether there is another part.
	var buffer bytes.Buffer
	read, err := buffer.ReadFrom(io.LimitReader(content, partSize+1))
	if err != nil {
		return 0, err
	}
	if c.provider.singleUpload && read > partSize {
		rest, err := buffer.ReadFrom(content)
		if err != nil {
			return 0, err
		}
		read += rest
		partSize = read
	}

	if read <= partSize {
		if read < size {
			return 0, fmt.Errorf("the file has %d bytes instead of %d: %w", read, size, io.ErrUnexpectedEOF)
		}

		if !c.provider.singleUpload {
			header = header.Clone()
			header.Set("Content-Md5", contentMD5(buffer.Bytes()))
		}
		request := s3Request{method: http.MethodPut, key: key, header: header, body: buffer.Bytes()}

		return read, c.withBucket(ctx, bucketHeader, func() error {
			_, err := c.do(ctx, request, nil)
			return err
		})
	}

	return c.putParts(ctx, key, header, bucketHeader, io.MultiReader(&buffer, content), size, partSize)
}

type s3Part struct {
	PartNumber int    `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
}

func (c *s3Client) putParts(
	ctx context.Context, key string, header, bucketHeader http.Header, content io.Reader, size, partSize int64,
) (total int64, err error) {
	var upload struct {
		UploadID string `xml:"UploadId"`
	}
	if err := c.withBucket(ctx, bucketHeader, func() error {
		_, err := c.do(ctx, s3Request{
			method: http.MethodPost, key: key, query: url.Values{"uploads": {""}}, header: header,
		}, &upload)
		return err
	}); err != nil {
		return 0, err
	}
	// Without an ID, the cleanup below would delete the object that is stored now.
	if upload.UploadID == "" {
		return 0, errors.New("s3: the server did not return an upload id")
	}

	query := url.Values{"uploadId": {upload.UploadID}}
	defer func() {
		if err != nil {
			// The parts would use storage until they are deleted.
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s3CleanupTimeout)
			defer cancel()
			_, _ = c.do(cleanupCtx, s3Request{method: http.MethodDelete, key: key, query: query}, nil)
		}
	}()

	parts := []s3Part{}
	buffer := make([]byte, partSize)
	for {
		read, readErr := io.ReadFull(content, buffer)
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return 0, readErr
		}
		if read == 0 {
			break
		}

		part := s3Part{PartNumber: len(parts) + 1}
		responseHeader, err := c.do(ctx, s3Request{
			method: http.MethodPut,
			key:    key,
			query:  url.Values{"partNumber": {strconv.Itoa(part.PartNumber)}, "uploadId": {upload.UploadID}},
			header: http.Header{"Content-Type": {s3MimeOctetStream}, "Content-Md5": {contentMD5(buffer[:read])}},
			body:   buffer[:read],
		}, nil)
		if err != nil {
			return 0, err
		}
		part.ETag = responseHeader.Get("ETag")
		parts = append(parts, part)
		total += int64(read)
	}
	if total < size {
		return 0, fmt.Errorf("the file has %d bytes instead of %d: %w", total, size, io.ErrUnexpectedEOF)
	}

	return total, c.completeUpload(ctx, key, query, parts)
}

func (c *s3Client) completeUpload(ctx context.Context, key string, query url.Values, parts []s3Part) error {
	body, err := xml.Marshal(struct {
		XMLName struct{} `xml:"http://s3.amazonaws.com/doc/2006-03-01/ CompleteMultipartUpload"`
		Parts   []s3Part `xml:"Part"`
	}{Parts: parts})
	if err != nil {
		return err
	}

	// An error can also come after the status 200 was sent.
	var result struct {
		s3Error

		XMLName xml.Name
	}
	if _, err := c.do(ctx, s3Request{
		method: http.MethodPost, key: key, query: query, header: http.Header{"Content-Type": {s3MimeXML}}, body: body,
	}, &result); err != nil {
		return err
	}
	if result.XMLName.Local == "Error" {
		return &s3Error{Status: http.StatusOK, Code: result.Code, Message: result.Message}
	}

	return nil
}

func contentMD5(content []byte) string {
	hash := md5.Sum(content) //nolint:gosec // see above
	return base64.StdEncoding.EncodeToString(hash[:])
}

// withBucket calls store again after creating the bucket, if it does not exist. Checking
// it before would need permissions that keys for storing files often do not have.
func (c *s3Client) withBucket(ctx context.Context, header http.Header, store func() error) error {
	err := store()
	if s3ErrorCode(err) != s3CodeNoSuchBucket {
		return err
	}

	if createErr := c.createBucket(ctx, header); createErr != nil {
		return errors.Join(err, fmt.Errorf("create the bucket %s: %w", c.bucket, createErr))
	}

	return store()
}

func (c *s3Client) createBucket(ctx context.Context, header http.Header) error {
	request := s3Request{method: http.MethodPut, header: header}
	c.mu.RLock()
	region := c.region
	c.mu.RUnlock()
	if c.endpoint == nil && region != s3DefaultRegion {
		// Only AWS requires the region, some other services reject it.
		request.body = []byte(`<CreateBucketConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/">` +
			`<LocationConstraint>` + region + `</LocationConstraint></CreateBucketConfiguration>`)
	}

	_, err := c.do(ctx, request, nil)
	switch s3ErrorCode(err) {
	case "BucketAlreadyOwnedByYou", "BucketAlreadyExists", "BucketNameUnavailable":
		// Another instance was faster. If it is the bucket of another account, storing
		// the file fails.
		return nil
	}

	return err
}

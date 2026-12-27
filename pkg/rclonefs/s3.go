package rclonefs

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/rclone/rclone/backend/s3"
	rclonefs "github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
)

type RcloneS3Config struct {
	Name            string              `json:"name"`
	Root            string              `json:"root"`
	Provider        string              `json:"provider"`
	Bucket          string              `json:"bucket"`
	Region          string              `json:"region"`
	Endpoint        string              `json:"endpoint"`
	ChunkSize       rclonefs.SizeSuffix `json:"chunk_size"`
	CopyCutoff      rclonefs.SizeSuffix `json:"copy_cutoff"`
	ForcePathStyle  bool                `json:"force_path_style"`
	AccessKeyID     string              `json:"access_key_id"`
	SecretAccessKey string              `json:"secret_access_key"`
	BaseURL         string              `json:"base_url"`
	ACL             string              `json:"acl"`
	BucketACL       string              `json:"bucket_acl"`
	Private         bool                `json:"private"`
	Proxy           bool                `json:"proxy"`
}

type RcloneS3 struct {
	*fs.DiskBase
	*BaseRcloneDisk

	config *RcloneS3Config
}

func NewS3(config *RcloneS3Config) (fs.Disk, error) {
	if config.ChunkSize < rclonefs.SizeSuffix(1024*1024*5) {
		config.ChunkSize = rclonefs.SizeSuffix(1024 * 1024 * 5)
	}

	if config.CopyCutoff < rclonefs.SizeSuffixBase {
		config.CopyCutoff = rclonefs.SizeSuffixBase
	}

	diskBase := &fs.DiskBase{
		DiskName: config.Name,
		Root:     config.Root,
	}

	rs3 := &RcloneS3{
		config:   config,
		DiskBase: diskBase,
		BaseRcloneDisk: &BaseRcloneDisk{
			Disk:           config.Name,
			UploadFilePath: diskBase.UploadFilePath,
			IsAllowedMime:  diskBase.IsAllowedMime,
		},
	}

	rs3.GetURL = rs3.URL
	cfgMap := &configmap.Simple{}
	cfgMap.Set("provider", config.Provider)
	cfgMap.Set("bucket", config.Bucket)
	cfgMap.Set("region", config.Region)
	cfgMap.Set("endpoint", config.Endpoint)
	cfgMap.Set("chunk_size", config.ChunkSize.String())
	cfgMap.Set("copy_cutoff", config.CopyCutoff.String())
	// Options that are not set are zero here, the defaults of rclone do not apply. Without a
	// number of parts, each file is one part, whatever the chunk size is.
	cfgMap.Set("max_upload_parts", "10000")
	// Some servers reject the empty part of an empty file, so upload it without parts. Other
	// files keep using parts, because rclone can only send those again after an error.
	if !signsContent(config) {
		cfgMap.Set("upload_cutoff", "1B")
	}
	cfgMap.Set("access_key_id", config.AccessKeyID)
	cfgMap.Set("secret_access_key", config.SecretAccessKey)
	cfgMap.Set("acl", config.ACL)
	cfgMap.Set("bucket_acl", config.BucketACL)

	forcePathStyle := !utils.IsValidDNSLabel(config.Bucket) ||
		config.ForcePathStyle ||
		config.Provider == "Minio"

	if forcePathStyle {
		cfgMap.Set("force_path_style", "true")
	}

	if strings.ToLower(config.Provider) == "linode" {
		cfgMap.Set("use_already_exists", "false")
	}

	// The slash at the end tells rclone that the root is a directory. It asks the
	// server otherwise, and takes an empty or unreachable directory for a file.
	root := config.Bucket + "/" + strings.TrimRight(config.Root, "/") + "/"
	fsDriver, err := s3.NewFs(context.Background(), config.Name, root, cfgMap)
	if err != nil {
		return nil, err
	}

	rs3.Fs = fsDriver

	return rs3, nil
}

// signsContent returns whether rclone signs the content of files. It cannot do that for a
// file without parts. With https, it never has to.
func signsContent(config *RcloneS3Config) bool {
	return strings.HasPrefix(config.Endpoint, "http://") &&
		slices.Contains([]string{"AWS", "Intercolo", "Zata"}, config.Provider)
}

func (r *RcloneS3) Root() string {
	return r.config.Root
}

func (r *RcloneS3) LocalPublicPath() string {
	return ""
}

// URL returns the URL of a file. Private files have none.
func (r *RcloneS3) URL(filepath string) string {
	if r.config.Private {
		return ""
	}

	endpointURL, err := url.Parse(r.config.BaseURL)
	if err != nil {
		return ""
	}

	// Ensure the base URL does not end with a slash
	host := endpointURL.Host
	host = strings.TrimSuffix(host, "/")

	// Ensure the file path does not start with a slash
	cleanPath := path.Join(r.config.Root, filepath)
	cleanPath = strings.TrimPrefix(cleanPath, "/")
	cleanedURL := fmt.Sprintf("%s://%s/%s", endpointURL.Scheme, host, cleanPath)

	return cleanedURL
}

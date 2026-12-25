package rclonefs

import (
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	rclonefs "github.com/rclone/rclone/fs"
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
	forcePathStyle := !utils.IsValidDNSLabel(config.Bucket) ||
		config.ForcePathStyle ||
		config.Provider == "Minio"

	fsDriver, err := newS3Fs(config, forcePathStyle)
	if err != nil {
		return nil, err
	}

	rs3.Fs = fsDriver

	return rs3, nil
}

func (r *RcloneS3) Root() string {
	return r.config.Root
}

func (r *RcloneS3) LocalPublicPath() string {
	return ""
}

func (r *RcloneS3) URL(filepath string) string {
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

package fs

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsThumbnailPath(t *testing.T) {
	for name, want := range map[string]bool{
		".thumbnails": true, ".thumbnails/a": true, "/.thumbnails/a": true, "./.thumbnails/a": true, `.thumbnails\a`: true,
		"a/../.thumbnails/a": true, "//.Thumbnails//a": true, ".thumbnails. /a": true, "../.thumbnails/a": true,
		".thumbnails::$INDEX_ALLOCATION/a": true, ".thumbnails:$I30:$INDEX_ALLOCATION/a": true, ". /.thumbnails/a": true,
		".../.thumbnails/a": true, ".thumbnailx:a": false, "a:.thumbnails/a": false, "... ": false,
		"": false, "/": false, "2026/01/a.jpg": false, "a/.thumbnails/a": false, ".thumbnails2/a": false, "thumbnails/a": false,
	} {
		assert.Equal(t, want, IsThumbnailPath(name), name)
	}
}

// Windows can give a directory a second name. It has numbers if there are similar names.
func TestIsThumbnailPathWithShortName(t *testing.T) {
	for _, name := range []string{"THUMBN~1/a", "thumbn~2", "/THUMBN~12/a", "TH1A2F~1/a", "THUMBN~1::$INDEX_ALLOCATION/a"} {
		assert.Equal(t, runtime.GOOS == "windows", IsThumbnailPath(name), name)
	}
	for _, name := range []string{"THUMB~1/a", "THUMBN/a", "THUMBN~/a", "THUMBN~X/a", "THXYZW~1/a", "PHOTOS~1/a", "a/THUMBN~1"} {
		assert.False(t, IsThumbnailPath(name), name)
	}
}

func TestCanHaveThumbnails(t *testing.T) {
	for contentType, want := range map[string]bool{
		"image/jpeg": true, "IMAGE/PNG": true, "image/webp; a=b": true, "image/gif": true, "image/bmp": true,
		"": false, "image/svg+xml": false, "image/avif": false, "image/x-icon": false, "text/plain": false, "video/mp4": false,
	} {
		assert.Equal(t, want, CanHaveThumbnails(contentType), contentType)
	}
}

func TestCloneOfThumbnailsConfig(t *testing.T) {
	config := &Config{StorageConfig: &StorageConfig{Thumbnails: &ThumbnailsConfig{
		Sizes: map[string]*ThumbnailSize{"small": {Width: 10}}, MaxPixels: 5, Concurrency: 3,
	}}}
	clone := config.Clone().StorageConfig.Thumbnails
	assert.Equal(t, config.StorageConfig.Thumbnails, clone)
	clone.Sizes["small"].Width = 20
	clone.Sizes["large"] = &ThumbnailSize{}
	assert.Equal(t, 10, config.StorageConfig.Thumbnails.Sizes["small"].Width)
	assert.Len(t, config.StorageConfig.Thumbnails.Sizes, 1)

	config.StorageConfig.Thumbnails = nil
	assert.Nil(t, config.Clone().StorageConfig.Thumbnails)
	require.NoError(t, config.StorageConfig.Thumbnails.Prepare())
}

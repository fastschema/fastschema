package fs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
)

const (
	// ThumbnailInside scales an image until it fits into the size.
	ThumbnailInside = "inside"
	// ThumbnailCover fills the size, and cuts off what is outside of it.
	ThumbnailCover = "cover"

	DefaultThumbnailMaxPixels   = 40_000_000
	DefaultThumbnailConcurrency = 2

	maxThumbnailSizes       = 10
	maxThumbnailSide        = 4096
	maxThumbnailMaxPixels   = 250_000_000
	maxThumbnailConcurrency = 64
)

var thumbnailName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,31}$`)

// ThumbnailsConfig has the small versions that images can have. They are made when they
// are requested for the first time.
type ThumbnailsConfig struct {
	// Sizes are the only sizes that clients can ask for, by their names.
	Sizes map[string]*ThumbnailSize `json:"sizes"`
	// MaxPixels is how many pixels an image can have to get thumbnails. It also limits the
	// memory of all images that are decoded at the same time: 12 bytes for each of these
	// pixels, but at least 150 MB and 5 bytes for each, and one thumbnail. The default is 40
	// million.
	MaxPixels int `json:"max_pixels,omitempty"`
	// Concurrency is how many images the app decodes at the same time, if the memory is
	// enough for them. The default is 2.
	Concurrency int `json:"concurrency,omitempty"`
}

// ThumbnailSize is the largest size of a thumbnail in pixels. An image is never enlarged.
type ThumbnailSize struct {
	Width  int    `json:"width,omitempty"`  // 0 for any width
	Height int    `json:"height,omitempty"` // 0 for any height
	Fit    string `json:"fit"`              // ThumbnailInside or ThumbnailCover, the default is inside
}

// UnmarshalJSON refuses names that do not exist, because a mistake in one would otherwise
// only show as thumbnails with another size.
func (tc *ThumbnailsConfig) UnmarshalJSON(data []byte) error {
	type config ThumbnailsConfig
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode((*config)(tc)); err != nil {
		return fmt.Errorf("thumbnails: %w", err)
	}

	return nil
}

func (tc *ThumbnailsConfig) Clone() *ThumbnailsConfig {
	if tc == nil {
		return nil
	}

	clone := *tc
	clone.Sizes = make(map[string]*ThumbnailSize, len(tc.Sizes))
	for name, size := range tc.Sizes {
		if size != nil {
			copied := *size
			size = &copied
		}
		clone.Sizes[name] = size
	}

	return &clone
}

// Prepare sets the defaults and returns an error for settings that are not valid.
func (tc *ThumbnailsConfig) Prepare() error {
	if tc == nil {
		return nil
	}
	if len(tc.Sizes) == 0 {
		return errors.New(`thumbnails: sizes must have at least one size, such as {"small": {"width": 300, "height": 300}}`)
	}
	if len(tc.Sizes) > maxThumbnailSizes {
		return fmt.Errorf("thumbnails: there can be at most %d sizes", maxThumbnailSizes)
	}
	for name, size := range tc.Sizes {
		if !thumbnailName.MatchString(name) {
			return fmt.Errorf("thumbnails: the name %q can only have up to 32 letters, digits, - and _", name)
		}
		if err := size.prepare(); err != nil {
			return fmt.Errorf("thumbnails: the size %q %w", name, err)
		}
	}

	if tc.MaxPixels == 0 {
		tc.MaxPixels = DefaultThumbnailMaxPixels
	}
	if tc.MaxPixels < 0 || tc.MaxPixels > maxThumbnailMaxPixels {
		return fmt.Errorf("thumbnails: max_pixels must be between 1 and %d", maxThumbnailMaxPixels)
	}
	if tc.Concurrency == 0 {
		tc.Concurrency = DefaultThumbnailConcurrency
	}
	if tc.Concurrency < 0 || tc.Concurrency > maxThumbnailConcurrency {
		return fmt.Errorf("thumbnails: concurrency must be between 1 and %d", maxThumbnailConcurrency)
	}

	return nil
}

func (s *ThumbnailSize) prepare() error {
	if s == nil || (s.Width == 0 && s.Height == 0) {
		return errors.New("needs a width or a height")
	}
	if min(s.Width, s.Height) < 0 || max(s.Width, s.Height) > maxThumbnailSide {
		return fmt.Errorf("must have a width and a height between 1 and %d", maxThumbnailSide)
	}

	switch s.Fit {
	case "":
		s.Fit = ThumbnailInside
	case ThumbnailInside:
	case ThumbnailCover:
		if s.Width == 0 || s.Height == 0 {
			return errors.New(`needs a width and a height for the fit "cover"`)
		}
	default:
		return fmt.Errorf(`has the fit %q, which must be "inside" or "cover"`, s.Fit)
	}

	return nil
}

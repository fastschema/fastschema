package fs

import (
	"mime"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Browsers run the scripts of active content on the origin that serves it.

var (
	pageExtensions = []string{
		".htm", ".html", ".shtml", ".xht", ".xhtml", ".mht", ".mhtml", ".hta", ".svg", ".svgz",
	}
	svgHeader = regexp.MustCompile(`(?is)^\x{FEFF}?(\s|<\?xml.*?\?>|<!--.*?-->|<!doctype\s[^>\[]*(\[.*?\]\s*)?>)*<svg[\s>/]`)
)

// DetectContentType is http.DetectContentType, but it also recognizes SVG images.
func DetectContentType(header []byte) string {
	if svgHeader.Match(header) {
		return "image/svg+xml"
	}

	return http.DetectContentType(header)
}

// IsPage reports whether a file is an HTML page, an SVG image or the like, by its
// name or by its content type. Users must not upload them.
func IsPage(name, contentType string) bool {
	// The name can end with characters that some file systems remove.
	extension := strings.ToLower(filepath.Ext(strings.TrimRight(name, ". ")))

	return slices.Contains(pageExtensions, extension) ||
		slices.Contains([]string{"text/html", "application/xhtml+xml", "image/svg+xml"}, mediaType(contentType))
}

// IsActiveContent reports whether browsers may run scripts of a response with the
// content type. In addition to pages, this includes all XML documents.
func IsActiveContent(contentType string) bool {
	switch media := mediaType(contentType); media {
	case "text/html", "text/xml", "application/xml", "text/xsl", "multipart/related", "message/rfc822":
		return true
	default:
		return strings.HasSuffix(media, "+xml")
	}
}

func mediaType(contentType string) string {
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		media, _, _ = strings.Cut(contentType, ";")
	}

	return strings.ToLower(strings.TrimSpace(media))
}

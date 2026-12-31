package outbound

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// sharedHeaders are the headers that another host receives after a redirect. All
// others may have a secret.
var sharedHeaders = []string{
	"Accept",
	"Accept-Language",
	"Content-Language",
	"Content-Type",
	"User-Agent",
}

func checkRedirect(options Options) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if options.MaxRedirects <= 0 {
			return http.ErrUseLastResponse
		}
		if len(via) > options.MaxRedirects {
			return ErrTooManyRedirects
		}
		if err := checkURL(req.URL, options); err != nil {
			return err
		}

		// It has the URL with the query, which can have a secret.
		req.Header.Del("Referer")

		// The headers are those of the first request, so they would come back after a
		// redirect to another host and back.
		for _, previous := range via {
			if !sameOrigin(previous.URL, req.URL) {
				keepSharedHeaders(req.Header)
				break
			}
		}

		return nil
	}
}

func keepSharedHeaders(headers http.Header) {
	shared := http.Header{}
	for _, name := range sharedHeaders {
		if values, ok := headers[name]; ok {
			shared[name] = values
		}
	}

	clear(headers)
	maps.Copy(headers, shared)
}

func checkURL(u *url.URL, options Options) error {
	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return &refusedError{"only http and https URLs are allowed", ErrURLNotAllowed}
	case u.Hostname() == "":
		return &refusedError{"the URL has no host", ErrURLNotAllowed}
	case u.User != nil:
		return &refusedError{"a URL with a user name or password is not allowed", ErrURLNotAllowed}
	}

	if options.CheckURL != nil {
		if err := options.CheckURL(u); err != nil {
			return &refusedError{err.Error(), err}
		}
	}

	return nil
}

func checkHeaders(headers http.Header) error {
	for name, values := range headers {
		if !httpguts.ValidHeaderFieldName(name) {
			return &refusedError{"a request header has an invalid name", ErrInvalidHeader}
		}
		if slices.ContainsFunc(values, func(value string) bool { return !httpguts.ValidHeaderFieldValue(value) }) {
			return &refusedError{"the value of the request header " + name + " is not valid", ErrInvalidHeader}
		}
	}

	return nil
}

func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && Port(a) == Port(b)
}

// Port returns the port of the URL, or the default one of its scheme.
func Port(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}

	return DefaultPort(u.Scheme)
}

// DefaultPort returns the port of http or https URLs without a port.
func DefaultPort(scheme string) string {
	if scheme == "https" {
		return "443"
	}

	return "80"
}

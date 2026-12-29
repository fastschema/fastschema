package restfulresolver

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
)

const (
	defaultCORSMethods = "GET, POST, PUT, PATCH, DELETE, OPTIONS"
	defaultCORSHeaders = "Accept, Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization, X-Auth-Token, Range"
)

// CORS decides which pages of other origins may read the responses. A nil CORS
// allows all of them, without the cookies of the user.
type CORS struct {
	any         bool
	origins     []string
	subdomains  [][2]string // scheme with "://", and the domain with a leading dot
	credentials bool
	methods     string
	headers     string
	maxAge      string
}

var defaultCORS = &CORS{any: true, methods: defaultCORSMethods, headers: defaultCORSHeaders}

// ParseCORS checks the config and prepares it for requests.
func ParseCORS(config *fs.CORSConfig) (*CORS, error) {
	if config == nil {
		return defaultCORS, nil
	}

	cors := &CORS{
		any:         len(config.AllowedOrigins) == 0 || utils.Contains(config.AllowedOrigins, anyOrigin),
		credentials: config.AllowCredentials,
		methods:     defaultCORSMethods,
		headers:     defaultCORSHeaders,
	}

	if cors.any && cors.credentials {
		return nil, errors.New("CORS credentials need a list of allowed origins, because browsers " +
			"do not accept them for all origins. Set CORS_ALLOWED_ORIGINS or turn CORS_ALLOW_CREDENTIALS off")
	}

	if len(config.AllowedMethods) > 0 {
		cors.methods = strings.Join(config.AllowedMethods, ", ")
	}

	if len(config.AllowedHeaders) > 0 {
		cors.headers = strings.Join(config.AllowedHeaders, ", ")
	}

	if config.MaxAge > 0 {
		cors.maxAge = strconv.Itoa(config.MaxAge)
	}

	for _, value := range config.AllowedOrigins {
		if value == anyOrigin {
			continue
		}

		if err := cors.addOrigin(value); err != nil {
			return nil, err
		}
	}

	return cors, nil
}

func (cors *CORS) addOrigin(value string) error {
	origin, _ := parseOrigin(value)
	u, err := url.Parse(value)
	scheme, host, _ := strings.Cut(origin, "://")
	domain, isWildcard := strings.CutPrefix(host, "*.")
	if err != nil || origin == "" || u.User != nil || strings.Trim(u.Path, "/") != "" ||
		domain == "" || strings.Contains(domain, "*") {
		return fmt.Errorf(
			"invalid CORS origin %q, it must look like https://app.example.com or https://*.example.com", value,
		)
	}

	if isWildcard {
		cors.subdomains = append(cors.subdomains, [2]string{scheme + "://", "." + domain})
	} else {
		cors.origins = append(cors.origins, origin)
	}

	return nil
}

// Names reports whether the value of an Origin header is in the list of allowed origins.
// An origin that is only allowed because all of them are is not in the list.
func (cors *CORS) Names(header string) bool {
	return cors != nil && cors.allows(header)
}

// allows reports whether the value of an Origin header is in the list.
func (cors *CORS) allows(header string) bool {
	origin, _ := parseOrigin(header)
	if origin == "" {
		return false // Such as "null", the origin of sandboxed pages and local files.
	}

	if utils.Contains(cors.origins, origin) {
		return true
	}

	for _, subdomain := range cors.subdomains {
		host, sameScheme := strings.CutPrefix(origin, subdomain[0])
		// The dot belongs to the domain: evil-example.com is not a subdomain.
		if name, ok := strings.CutSuffix(host, subdomain[1]); sameScheme && ok && name != "" {
			return true
		}
	}

	return false
}

// CreateMiddlewareCORS adds the headers for pages of other origins and answers
// OPTIONS requests.
func CreateMiddlewareCORS(cors *CORS) Handler {
	if cors == nil {
		cors = defaultCORS
	}

	return func(c *Context) error {
		allowedOrigin := anyOrigin
		if !cors.any {
			// Caches must not reuse the response for another origin.
			c.ctx.Vary("Origin")
			if allowedOrigin = c.Header("Origin"); !cors.allows(allowedOrigin) {
				allowedOrigin = ""
			}
		}

		if allowedOrigin != "" {
			c.Header("Access-Control-Allow-Origin", allowedOrigin)
			c.Header("Access-Control-Allow-Methods", cors.methods)
			c.Header("Access-Control-Allow-Headers", cors.headers)
			if cors.credentials {
				c.Header("Access-Control-Allow-Credentials", "true")
			}
			if cors.maxAge != "" {
				c.Header("Access-Control-Max-Age", cors.maxAge)
			}
		}

		if c.Method() == "OPTIONS" {
			c.Status(200)
			return nil
		}

		return c.Next()
	}
}

// MiddlewareCors allows the pages of all origins.
func MiddlewareCors(c *Context) error {
	return allowAllOrigins(c)
}

var allowAllOrigins = CreateMiddlewareCORS(nil)

// HasOrigin reports whether the value of an Origin header is the origin of a URL.
func HasOrigin(url, header string) bool {
	origin, _ := parseOrigin(url)
	sender, _ := parseOrigin(header)

	return origin != "" && origin == sender
}

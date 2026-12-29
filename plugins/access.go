package plugins

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/outbound"
	"golang.org/x/net/idna"
)

// access is what a plugin can use outside of the app. It is a copy of the config from
// before any plugin runs, because a plugin can change the config of the app.
type access struct {
	restrictFiles bool // see ownFiles
	fetchHosts    []hostPattern
	fetchTimeout  time.Duration
	fetchMaxSize  int64
	maxCalls      int
	mail          bool
	secrets       []string
	jobs          bool
	maxJobs       int
}

// hostPattern is an entry of PluginConfig.FetchHosts.
type hostPattern struct {
	host       string // empty for all hosts
	subdomains bool   // only the subdomains of host
	port       string // empty for the default ports of http and https
	anyPort    bool
}

var (
	hostPatternRegexp = regexp.MustCompile(`^(\*\.)?([a-z0-9_]([a-z0-9_-]*[a-z0-9_])?)(\.[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?)*$`)
	secretNameRegexp  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

	// The variables of FastSchema, which have the keys and passwords of the app. Those of
	// the PostgreSQL client begin with PG.
	reservedVariables = []string{
		"AUDIT", "AUTH", "MAIL", "MAX_REQUEST_BODY_SIZE", "ROLE_PERMISSION_SETTINGS", "SCHEMA_KEEP_VERSIONS",
		"SCHEMA_STORE", "STORAGE",
	}
	reservedPrefixes = []string{
		"APP_", "AUDIT_", "AUTH_", "CORS_", "DB_", "FASTSCHEMA_", "LOG_", "MAIL_", "OUTBOUND_", "PG",
		"STORAGE_", "WEBHOOK_",
	}
)

// ValidateConfig returns an error if the config has a host or a secret that is not
// valid or not permitted.
func ValidateConfig(config *fs.PluginConfig) error {
	_, err := newAccess(config)
	return err
}

func newAccess(config *fs.PluginConfig) (*access, error) {
	if config == nil {
		config = &fs.PluginConfig{}
	}

	a := &access{
		restrictFiles: config.RestrictFiles,
		fetchTimeout:  time.Duration(config.FetchTimeout) * time.Second,
		fetchMaxSize:  int64(config.FetchMaxSize),
		maxCalls:      config.MaxExternalCalls,
		mail:          config.Mail,
		secrets:       slices.Clone(config.Secrets),
		jobs:          config.JobsEnabled(),
		maxJobs:       config.MaxJobs,
	}
	if a.fetchTimeout <= 0 {
		a.fetchTimeout = fs.DefaultPluginFetchTimeout * time.Second
	}
	if a.fetchMaxSize <= 0 {
		a.fetchMaxSize = fs.DefaultPluginFetchMaxSize
	}
	if a.maxCalls <= 0 {
		a.maxCalls = fs.DefaultPluginMaxExternalCalls
	}
	if a.maxJobs <= 0 {
		a.maxJobs = fs.DefaultPluginMaxJobs
	}

	for _, value := range config.FetchHosts {
		pattern, ok := parseHostPattern(value)
		if !ok {
			return nil, fmt.Errorf(
				"plugin_config.fetch_hosts (APP_PLUGIN_FETCH_HOSTS): invalid host %q: use a form like api.example.com, "+
					"api.example.com:8443, *.example.com or *", value,
			)
		}
		a.fetchHosts = append(a.fetchHosts, pattern)
	}

	for _, name := range config.Secrets {
		if err := checkSecretName(name); err != nil {
			return nil, fmt.Errorf("plugin_config.secrets (APP_PLUGIN_SECRETS): %w", err)
		}
	}

	return a, nil
}

func parseHostPattern(value string) (pattern hostPattern, ok bool) {
	if value == "*" {
		return hostPattern{anyPort: true}, true
	}

	host := value
	// The colons of an IPv6 address are inside of brackets.
	if i := strings.LastIndex(value, ":"); i > strings.LastIndex(value, "]") {
		host, pattern.port = value[:i], value[i+1:]
		if port, err := strconv.ParseUint(pattern.port, 10, 16); err != nil || port == 0 {
			return pattern, false
		}
	}

	if host == "*" {
		return pattern, true
	}

	if address, found := strings.CutPrefix(host, "["); found {
		addr, err := netip.ParseAddr(strings.TrimSuffix(address, "]"))
		pattern.host = addr.String()
		return pattern, err == nil && addr.Is6() && strings.HasSuffix(address, "]")
	}

	host, pattern.subdomains = strings.CutPrefix(host, "*.")
	pattern.host = normalizeHost(host)

	return pattern, hostPatternRegexp.MatchString(pattern.host)
}

// normalizeHost returns the form in which hosts are compared, or an empty string.
func normalizeHost(host string) string {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.String()
	}

	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if isASCII(host) {
		return host
	}

	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil {
		return ""
	}

	return ascii
}

func isASCII(value string) bool {
	return !strings.ContainsFunc(value, func(r rune) bool { return r > '~' })
}

func (p hostPattern) matches(u *url.URL, host string) bool {
	switch {
	case p.anyPort:
	case p.port != "" && p.port != outbound.Port(u):
		return false
	case p.port == "" && outbound.Port(u) != outbound.DefaultPort(u.Scheme):
		return false
	}

	if p.host == "" {
		return true
	}
	if p.subdomains {
		return strings.HasSuffix(host, "."+p.host)
	}

	return host == p.host
}

// checkURL returns an error if fetch must not call the host of the URL.
func (a *access) checkURL(u *url.URL) error {
	host := normalizeHost(u.Hostname())
	if host != "" && slices.ContainsFunc(a.fetchHosts, func(p hostPattern) bool { return p.matches(u, host) }) {
		return nil
	}

	return fmt.Errorf("the host %s is not permitted by APP_PLUGIN_FETCH_HOSTS", u.Host)
}

func checkSecretName(name string) error {
	if !secretNameRegexp.MatchString(name) {
		return fmt.Errorf("%q is not the name of an environment variable", name)
	}

	// The names do not depend on the case on Windows.
	upper := strings.ToUpper(name)
	if slices.Contains(reservedVariables, upper) ||
		slices.ContainsFunc(reservedPrefixes, func(prefix string) bool { return strings.HasPrefix(upper, prefix) }) {
		return fmt.Errorf("%s belongs to FastSchema, plugins must not read it", name)
	}

	return nil
}

var (
	errFetchOff = errors.New("fetch is off: no host is permitted by APP_PLUGIN_FETCH_HOSTS")
	errMailOff  = errors.New("$mailer is off: it is not permitted by APP_PLUGIN_MAIL")
)

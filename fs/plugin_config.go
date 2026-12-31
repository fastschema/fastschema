package fs

import "slices"

const (
	// DefaultPluginFetchTimeout is in seconds.
	DefaultPluginFetchTimeout = 10
	// DefaultPluginFetchMaxSize is in bytes.
	DefaultPluginFetchMaxSize = 5 << 20
	// DefaultPluginMaxExternalCalls is for the whole app.
	DefaultPluginMaxExternalCalls = 50
	// DefaultPluginMaxJobs is for one instance of the app.
	DefaultPluginMaxJobs = 4
)

// PluginConfig is what plugins can use outside of the app, which is off by default, and
// whether their jobs run. Plugins can not change it.
type PluginConfig struct {
	// RestrictFiles limits the files of the server that a plugin can use. It can read its
	// own directory and write nothing, instead of using all files in the directory of the
	// app. The objects of the app that it gets then only have the documented functions,
	// and SQLite refuses ATTACH and VACUUM for the whole app.
	RestrictFiles bool `json:"restrict_files"`
	// FetchHosts are the hosts that fetch can call: api.example.com, *.example.com for
	// all subdomains, or * for all hosts. A host without a port allows the default
	// ports of http and https, api.example.com:8443 only allows that port.
	FetchHosts   []string `json:"fetch_hosts"`
	FetchTimeout int      `json:"fetch_timeout"`  // Seconds for a request with its response, 0 for the default
	FetchMaxSize int      `json:"fetch_max_size"` // Bytes of a response, 0 for the default
	// MaxExternalCalls is how many calls of plugin functions can use fetch or $mailer at
	// the same time, in the whole app. Each of them holds a JavaScript runtime while it
	// waits. 0 for the default.
	MaxExternalCalls int `json:"max_external_calls"`
	// Mail lets plugins send mails with the default mail client.
	Mail bool `json:"mail"`
	// Secrets are the names of the environment variables that plugins can read. The
	// variables of FastSchema are refused.
	Secrets []string `json:"secrets"`
	// Jobs can be set to false, so that this instance of the app runs no jobs of plugins.
	Jobs *bool `json:"jobs,omitempty"`
	// MaxJobs is how many jobs of plugins run at the same time in this instance of the
	// app. The others wait. 0 for the default.
	MaxJobs int `json:"max_jobs"`
}

// JobsEnabled returns whether this instance of the app runs the jobs of plugins.
func (c *PluginConfig) JobsEnabled() bool {
	return c == nil || c.Jobs == nil || *c.Jobs
}

// Clone returns a deep copy of the plugin config.
func (c *PluginConfig) Clone() *PluginConfig {
	if c == nil {
		return nil
	}

	clone := *c
	clone.FetchHosts = slices.Clone(c.FetchHosts)
	clone.Secrets = slices.Clone(c.Secrets)
	if c.Jobs != nil {
		jobs := *c.Jobs
		clone.Jobs = &jobs
	}

	return &clone
}

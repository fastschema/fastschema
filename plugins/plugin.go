package plugins

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/outbound"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/qjs"
)

type AppLike interface {
	fs.Hookable
	DB() db.Client
	Resources() *fs.ResourcesManager
	Config() *fs.Config
	Logger() logger.Logger
	Dir() string
}

type Plugin struct {
	app              AppLike
	appConfig        *AppConfig
	name             string
	file             string
	dir              string
	bytecode         []byte
	wasmBytes        []byte // of QuickJS, or nil for the default
	runtime          *pluginRuntime
	limitInit        *qjs.Value // see limitScript
	access           *access
	limits           *limiter // nil if the files are not restricted
	outbound         *outbound.Client
	places           chan struct{} // see call.places
	pool             *runtimePool
	newRuntime       func(limit time.Duration, ctx context.Context) (*pluginRuntime, error)
	jobs             []*Job
	hooks            fs.Hooks
	exportedNames    []string
	runtimeSetupFunc func(rt *qjs.Runtime, inPool bool) error
}

type Manager struct {
	app              AppLike
	pluginsDir       string
	plugins          map[string]*Plugin
	places           chan struct{} // of all plugins
	runtimeSetupFunc func(rt *qjs.Runtime, inPool bool) error
}

func NewManager(
	app AppLike,
	dir string,
	runtimeSetupFunc func(rt *qjs.Runtime, inPool bool) error,
) (*Manager, error) {
	if dir == "" {
		return nil, errors.New("plugins: plugin dir is required")
	}

	return (&Manager{
		app:              app,
		pluginsDir:       dir,
		plugins:          map[string]*Plugin{},
		runtimeSetupFunc: runtimeSetupFunc,
	}).load()
}

func (m *Manager) load() (*Manager, error) {
	pluginDirs, err := filepath.Glob(path.Join(m.pluginsDir, "**"))
	if err != nil {
		return nil, err
	}

	for _, pluginDir := range pluginDirs {
		// The directory can have other files, such as .DS_Store or a README.
		if info, err := os.Stat(pluginDir); err != nil || !info.IsDir() || strings.HasPrefix(filepath.Base(pluginDir), ".") {
			continue
		}

		pluginName := filepath.Base(pluginDir)
		pluginDir = path.Join("data", "plugins", pluginDir[len(m.pluginsDir):])

		log.Printf("[Plugin] Loading plugin: %s\n", pluginName)
		plugin, err := NewPlugin(m.app, pluginDir, m.runtimeSetupFunc, nil)
		if err != nil {
			log.Printf("[Plugin] Failed to load plugin: %s\n", pluginName)
			return nil, err
		}

		// All plugins have the same config, so the places of the first one are enough.
		if m.places == nil {
			m.places = plugin.places
		}
		plugin.places = m.places
		m.plugins[plugin.name] = plugin
	}

	return m, nil
}

// sorted returns the plugins by name, so that their hooks always run in the same order.
func (m *Manager) sorted() []*Plugin {
	return slices.SortedFunc(maps.Values(m.plugins), func(a, b *Plugin) int {
		return strings.Compare(a.name, b.name)
	})
}

// Get returns the plugin by name
func (m *Manager) Get(name string) (*Plugin, bool) {
	plugin, ok := m.plugins[name]
	return plugin, ok
}

// Config allows plugins to update the app configuration before initialization
func (m *Manager) Config() error {
	for _, plugin := range m.sorted() {
		if err := plugin.Config(); err != nil {
			return err
		}
	}

	return nil
}

// Init initializes the plugin after the app and Config have been initialized
func (m *Manager) Init() error {
	for _, plugin := range m.sorted() {
		if err := plugin.Init(); err != nil {
			return err
		}
	}

	return nil
}

// NewPlugin creates a new plugin instance
//   - app: the fastschema app instance
//   - dir: the relative path to the plugin directory
func NewPlugin(
	app AppLike,
	pluginDir string,
	runtimeSetupFunc func(rt *qjs.Runtime, inPool bool) error,
	qjsWasmBytes []byte,
) (p *Plugin, err error) {
	name := filepath.Base(pluginDir)
	pluginFile := filepath.Join(pluginDir, "plugin.js")
	p = &Plugin{
		app:              app,
		name:             name,
		file:             pluginFile,
		dir:              pluginDir,
		hooks:            fs.Hooks{},
		wasmBytes:        qjsWasmBytes,
		runtimeSetupFunc: runtimeSetupFunc,
	}

	if p.access, err = newAccess(app.Config().PluginConfig); err != nil {
		return nil, err
	}

	if p.access.restrictFiles {
		p.limits = &limiter{p}
	}

	p.places = make(chan struct{}, p.access.maxCalls)

	if owner, ok := app.(interface{ OutboundClient() *outbound.Client }); ok {
		p.outbound = owner.OutboundClient()
	}
	if p.outbound == nil {
		p.outbound = outbound.New(outbound.Config{})
	}

	rt, err := qjs.New(p.runtimeOption(0))
	if err != nil {
		return nil, err
	}
	p.runtime = &pluginRuntime{Runtime: rt, plugin: p}

	// Compile plugin file to bytecode
	if p.bytecode, err = p.runtime.Compile(pluginFile, qjs.TypeModule()); err != nil {
		return nil, err
	}

	// Create pool
	p.newRuntime = func(limit time.Duration, ctx context.Context) (*pluginRuntime, error) {
		rt, err := qjs.New(p.runtimeOption(limit))
		if err != nil {
			return nil, err
		}

		result := &pluginRuntime{Runtime: rt, plugin: p, context: ctx}
		if err := p.evalPluginFile(result, true); err != nil {
			rt.Close()
			return nil, err
		}

		return result, nil
	}
	p.pool = newRuntimePool(func() (*pluginRuntime, error) {
		return p.newRuntime(p.timeout(), context.Background())
	})

	// Eval to get exported names
	if err := p.evalPluginFile(p.runtime, false); err != nil {
		return nil, err
	}
	if err := p.prepareInit(); err != nil {
		return nil, err
	}

	defaultExports := p.runtime.Context().Global().GetPropertyStr("defaultExports")
	for _, prop := range defaultExports.GetOwnProperties() {
		p.exportedNames = append(p.exportedNames, prop.String())
	}

	return p, nil
}

// timeout is how long a call can run, or 0 if there is no limit.
func (p *Plugin) timeout() time.Duration {
	return time.Duration(max(p.app.Config().PluginTimeout, 0)) * time.Second
}

func (p *Plugin) Name() string {
	return p.name
}

// EvalPluginFile runs the file of the plugin and sets the globals.
func (p *Plugin) EvalPluginFile(rt *qjs.Runtime, inPool bool) (err error) {
	return p.evalPluginFile(&pluginRuntime{Runtime: rt, plugin: p}, inPool)
}

func (p *Plugin) evalPluginFile(rt *pluginRuntime, inPool bool) (err error) {
	result, err := rt.Eval(p.file, qjs.Bytecode(p.bytecode), qjs.TypeModule())
	if err != nil {
		return err
	}

	if p.runtimeSetupFunc != nil {
		if err := p.runtimeSetupFunc(rt.Runtime, inPool); err != nil {
			return fmt.Errorf("plugin %s runtime setup error: %w", p.name, err)
		}
	}

	if err := rt.setGlobals(); err != nil {
		return fmt.Errorf("plugin %s globals: %w", p.name, err)
	}

	rt.Context().Global().SetPropertyStr("defaultExports", result)
	return nil
}

func (p *Plugin) WithJSFuncName(v *qjs.Value, cb func(jsFuncName string)) error {
	if v == nil || !v.IsFunction() {
		return fmt.Errorf("JS callback is nil or not a function: %s", v)
	}

	jsFuncName := v.GetPropertyStr("name").String()
	if jsFuncName == "" {
		return fmt.Errorf("%s/plugin.js JS callback name is empty", p.name)
	}

	if !utils.Contains(p.exportedNames, jsFuncName) {
		return fmt.Errorf("%s/plugin.js default export does not contain: '%s'", p.name, jsFuncName)
	}

	cb(jsFuncName)
	return nil
}

// InvokeJsFunc calls an exported function and returns its result as a Go value.
// If the function is async, it waits until the promise is settled.
func (p *Plugin) InvokeJsFunc(jsFuncName string, args ...any) (result any, err error) {
	rt, err := p.pool.get()
	if err != nil {
		return nil, err
	}

	start := time.Now()
	call := newCall(p.places, p.timeout(), args...)
	rt.call.Store(call)
	defer func() {
		// Requests that still run must not settle promises in the next call.
		unfinished := call.end()
		rt.call.Store(nil)
		err = replacedError(bodyError(call.parent, rt.refusedError(err)))

		if r := recover(); r != nil {
			// The state of the runtime is unknown, so it is not used again.
			result, err = nil, fmt.Errorf("plugin %s: %s: %v", p.name, jsFuncName, r)
			rt.Close()

			return
		}

		if timeout := p.timeout(); err != nil && timeout > 0 && time.Since(start) >= timeout {
			// The timers and promises of the stopped function would go on in the next call.
			rt.Close()

			return
		}

		if unfinished {
			// The code after these requests would run in the next call.
			rt.Close()
			if err == nil {
				p.warnUnfinished(jsFuncName)
			}

			return
		}

		p.pool.put(rt)
	}()

	// The call has the original context.
	if p.limits != nil {
		if args, err = p.limits.args(args); err != nil {
			return nil, fmt.Errorf("plugin %s: %s: %w", p.name, jsFuncName, err)
		}
	}

	// JS values belong to the runtime, which other goroutines can use after put.
	defaultExports := rt.Context().Global().GetPropertyStr("defaultExports")
	defer defaultExports.Free()

	value, err := defaultExports.Invoke(jsFuncName, args...)
	if err != nil {
		return nil, err
	}

	if value.IsPromise() {
		// Await frees the promise.
		if value, err = value.Await(); err != nil {
			return nil, err
		}
	}
	defer value.Free()

	// Converting undefined would leave an exception for the next call.
	if value.IsUndefined() || value.IsNull() {
		return nil, nil
	}

	if result, err = qjs.ToGoValue[any](value); err != nil {
		return nil, err
	}

	result = plainResult(result, value)
	if p.limits != nil {
		result = unlimited(result)
	}

	return result, nil
}

func (p *Plugin) warnUnfinished(jsFuncName string) {
	if logger := p.app.Logger(); logger != nil {
		logger.Warn(fmt.Sprintf(
			"plugin %s: %s ended before its requests, which are canceled. Use await with fetch", p.name, jsFuncName,
		))
	}
}

func (p *Plugin) Config() (err error) {
	defaultExports := p.runtime.Context().Global().GetPropertyStr("defaultExports")
	jsConfig := defaultExports.GetPropertyStr("Config")
	if jsConfig.IsUndefined() {
		return nil
	}

	if !jsConfig.IsFunction() {
		return fmt.Errorf("%s/plugin.js Plugin export 'Config' is not a function", p.name)
	}

	p.appConfig = NewAppConfig(p, p.app, nil)
	_, err = defaultExports.Invoke("Config", p.appConfig)
	p.appConfig.closed = true

	return cmp.Or(err, p.appConfig.jobError)
}

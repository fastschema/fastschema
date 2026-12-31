package plugins_test

import (
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/plugins"
	"github.com/fastschema/qjs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Many calls at once must not create a runtime each, because each one needs memory.
func TestBurstOfCallsSharesRuntimes(t *testing.T) {
	app, _ := newAccessPlugin(t, &fs.Config{}, `const local = () => 'local'; export default { local };`)
	var mu sync.Mutex
	creating, most, created := 0, 0, 0
	count := func(change int) {
		mu.Lock()
		defer mu.Unlock()
		creating += change
		most = max(most, creating)
		created += max(change, 0)
	}
	plugin, err := plugins.NewPlugin(app, "data/plugins/test-plugin", func(_ *qjs.Runtime, inPool bool) error {
		if inPool {
			count(1)
			time.Sleep(50 * time.Millisecond)
			count(-1)
		}
		return nil
	}, nil)
	require.NoError(t, err)

	calls := 5 * runtime.GOMAXPROCS(0)
	var wg sync.WaitGroup
	for range calls {
		wg.Go(func() {
			result, err := plugin.InvokeJsFunc("local")
			assert.NoError(t, err)
			assert.Equal(t, "local", result)
		})
	}
	wg.Wait()
	t.Logf("%d calls: %d runtimes, at most %d at the same time", calls, created, most)
	assert.LessOrEqual(t, most, runtime.GOMAXPROCS(0))
	assert.Less(t, created, calls)
}

//go:build unix

package fastschema_test

import (
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStartStopsOnSignals(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			app := startApp(t, &fs.Config{}, 500*time.Millisecond)
			status := app.requestSlow(t)
			require.NoError(t, syscall.Kill(os.Getpid(), sig))
			app.checkStopped(t, status)
		})
	}
}

func TestDisableSignalHandling(t *testing.T) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM)
	defer signal.Stop(signals)

	app := startApp(t, &fs.Config{DisableSignalHandling: true}, 100*time.Millisecond)
	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGTERM))
	<-signals
	select {
	case <-app.stopped:
		t.Fatal("the app must leave signals to its owner")
	case <-time.After(300 * time.Millisecond):
	}
	assert.NoError(t, app.Shutdown())
	assert.NoError(t, <-app.stopped)
}

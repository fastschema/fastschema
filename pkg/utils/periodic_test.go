package utils_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
)

func TestRunPeriodically(t *testing.T) {
	var calls atomic.Int32
	stop := utils.RunPeriodically(time.Millisecond, func(context.Context) error {
		calls.Add(1)
		return nil
	})
	assert.Eventually(t, func() bool { return calls.Load() > 2 }, 5*time.Second, time.Millisecond)
	stop()
	stopped := calls.Load()
	time.Sleep(20 * time.Millisecond)
	assert.Equal(t, stopped, calls.Load())

	// An error does not have to wait for the next interval.
	calls.Store(0)
	stop = utils.RunPeriodically(time.Hour, func(context.Context) error {
		calls.Add(1)
		return errors.New("locked")
	})
	assert.Eventually(t, func() bool { return calls.Load() == 2 }, 5*time.Second, time.Millisecond)
	stop()

	// Stop waits for the running call, whose context is canceled.
	started := make(chan struct{})
	var finished atomic.Bool
	stop = utils.RunPeriodically(time.Hour, func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		time.Sleep(20 * time.Millisecond)
		finished.Store(true)
		return ctx.Err()
	})
	<-started
	stop()
	assert.True(t, finished.Load())
}

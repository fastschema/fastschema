package webhookservice

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestPacerPauses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, started := newPacer(), time.Now()
		run := func(ctx context.Context, duration time.Duration) (waited time.Duration) {
			called := time.Now()
			p.run(ctx, waitLimit(), func() {
				waited = time.Since(called)
				time.Sleep(duration)
			})
			return waited
		}
		assert.Zero(t, run(t.Context(), 50*time.Millisecond))
		assert.Equal(t, 200*time.Millisecond, run(t.Context(), time.Minute))
		assert.Equal(t, maxPause, run(t.Context(), 50*time.Millisecond), "a pause has a limit")

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		assert.Zero(t, run(ctx, 0))
		assert.Equal(t, time.Minute+maxPause+300*time.Millisecond, time.Since(started))
	})
}

// Results are stored before their lease ends, whatever else waits for the same changes.
func TestPacerWaitsDoNotAddUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPacer()
		end := p.begin()
		var writers sync.WaitGroup
		waited := make([]time.Duration, 4)
		limit := waitLimit()
		for i := range waited {
			writers.Go(func() {
				called := time.Now()
				p.run(t.Context(), limit, func() {
					waited[i] = time.Since(called)
					time.Sleep(time.Second)
				})
			})
		}
		// Results that come later have their own limit. They must not hold up the others,
		// and not wait for them again.
		time.Sleep(10 * time.Second)
		var later time.Duration
		writers.Go(func() {
			called := time.Now()
			p.run(t.Context(), waitLimit(), func() { later = time.Since(called) })
		})
		writers.Wait()
		end()

		for _, wait := range waited {
			assert.GreaterOrEqual(t, wait, maxBulkWait)
			assert.LessOrEqual(t, wait, maxBulkWait+4*(time.Second+maxPause))
		}
		assert.LessOrEqual(t, later, maxBulkWait+maxPause)
	})
}

// A bulk change that begins during a pause counts, too.
func TestPacerBulkChangeDuringPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPacer()
		p.run(t.Context(), waitLimit(), func() { time.Sleep(time.Second) })
		called := time.Now()
		time.AfterFunc(time.Second, func() {
			end := p.begin()
			time.AfterFunc(10*time.Second, end)
		})
		p.run(t.Context(), waitLimit(), func() {})
		assert.Equal(t, 11*time.Second, time.Since(called))
	})
}

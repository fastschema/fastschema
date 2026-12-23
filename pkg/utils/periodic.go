package utils

import (
	"context"
	"time"
)

// periodicRetry is the first delay after an error. It doubles with every error.
var periodicRetry = time.Second

// RunPeriodically calls fn in the background, now and then once per interval. After
// an error it is called again sooner. The returned function cancels the context of
// fn and returns when fn does not run anymore.
func RunPeriodically(interval time.Duration, fn func(ctx context.Context) error) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		retry := periodicRetry
		for {
			wait := interval
			if err := fn(ctx); err != nil {
				wait = min(retry, interval)
				retry = wait * 2
			} else {
				retry = periodicRetry
			}

			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}()

	return func() {
		cancel()
		<-done
	}
}

package plugins

import (
	"context"
	"fmt"
	"time"
)

func SetAsyncInitTimeout(timeout time.Duration) (reset func()) {
	previous := asyncInitTimeout
	asyncInitTimeout = timeout

	return func() { asyncInitTimeout = previous }
}

func (p *Plugin) MaxExternalCalls() int { return cap(p.places) }

// RunJob runs a job of the plugin now.
func (p *Plugin) RunJob(ctx context.Context, name string) error {
	for _, job := range p.jobs {
		if job.name == name {
			return job.Run(ctx, time.Now(), time.Now())
		}
	}

	return fmt.Errorf("there is no job %s", name)
}

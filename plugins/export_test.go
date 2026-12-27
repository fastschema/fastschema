package plugins

import "time"

func SetAsyncInitTimeout(timeout time.Duration) (reset func()) {
	previous := asyncInitTimeout
	asyncInitTimeout = timeout

	return func() { asyncInitTimeout = previous }
}

func (p *Plugin) MaxExternalCalls() int { return cap(p.places) }

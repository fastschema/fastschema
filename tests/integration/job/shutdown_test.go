package job

import (
	"net/http"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	jobservice "github.com/fastschema/fastschema/services/job"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A scheduled time comes while the shutdown waits for a request.
func TestNoRunBeginsDuringTheShutdown(t *testing.T) {
	clearEnvs(t)
	dir, port, log := t.TempDir(), freePort(t), logger.CreateMockLogger(true)
	app, err := fastschema.New(&fs.Config{
		Dir: dir, Port: port, HideResourcesInfo: true, Logger: log, ShutdownTimeout: 30,
		DBConfig: &db.Config{Driver: "sqlite", Name: dir + "/jobs.db", Logger: log},
	})
	require.NoError(t, err)
	entered, release := make(chan struct{}), make(chan struct{})
	app.AddResource(fs.Get("slow", func(fs.Context, any) (int, error) {
		close(entered)
		<-release
		return 1, nil
	}, &fs.Meta{Public: true}))
	w := newWorld()
	job := (&database{plugin: "shutdown"}).newJob("* * * * *", "minute", nil)
	app.Services().Job().Configure([]jobservice.Job{job}, jobservice.Options{Clock: w.clock(0)})
	stopped, answers := startServer(t, app, port)

	w.add(time.Minute)
	w.until(t, func() bool { return len(job.all()) == 1 }, "the schedule works")
	status := make(chan int, 1)
	go func() {
		resp, err := http.Get("http://127.0.0.1:" + port + "/slow")
		if err != nil {
			status <- 0
			return
		}
		_ = resp.Body.Close()
		status <- resp.StatusCode
	}()
	<-entered

	result := make(chan error, 1)
	go func() { result <- app.Shutdown() }()
	require.Eventually(t, func() bool { return !answers() }, 20*time.Second, 10*time.Millisecond)
	w.add(time.Minute)
	w.settle()
	assert.Len(t, job.all(), 1, "a run has begun during the shutdown")
	close(release)
	assert.Equal(t, 200, <-status)
	assert.NoError(t, <-result)
	assert.NoError(t, <-stopped)
	assert.Len(t, job.all(), 1)
}

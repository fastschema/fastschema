package job

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tests share the table, but not the names of their jobs.
var tests = map[string]func(t *testing.T, d *database){
	"two-instances":                   testTwoInstances,
	"job-is-longer-than-its-interval": testJobIsLongerThanItsInterval,
	"lost-lease":                      testLostLease,
	"database-is-not-reachable":       testDatabaseIsNotReachable,
	"errors-of-jobs":                  testErrorsOfJobs,
	"places-for-jobs":                 testPlacesForJobs,
	"place-in-other-instance":         testPlaceInOtherInstance,
	"times-without-an-instance":       testTimesWithoutAnInstance,
	"stop":                            testStop,
	"stop-without-database":           testStopWithoutDatabase,
	"change-after-the-query":          testChangeAfterTheQuery,
	"start-while-a-run-ends":          testStartWhileARunEnds,
	"hooks":                           testHooks,
	"no-more-times":                   testNoMoreTimes,
	"without-jobs":                    testWithoutJobs,
	"database-does-not-answer":        testDatabaseDoesNotAnswer,
}

func testMigration(t *testing.T, d *database) {
	w, job := newWorld(), d.newJob("* * * * *", "later", nil)
	i := startInstance(t, d.first, w.clock(0), 1, job)
	for range 3 {
		w.add(time.Minute)
		// The first statements open a connection, which can take longer than settle.
		w.until(t, func() bool { return w.waiting() && w.waiting() }, "the instance is busy")
	}
	assert.Empty(t, job.all())
	require.Len(t, i.log.with(""), 1, "one warning")
	assert.Len(t, i.log.with("The table for jobs does not exist. Generate the migration"), 1)

	// A reload of the app replaces the client.
	d.first = d.connect()
	i.setDB(d.first)
	w.add(time.Minute)
	w.until(t, func() bool { return d.row(t, "later").State == "success" }, "run")
	assert.Equal(t, []int{4}, job.minutes())
	assert.Len(t, i.log.with(""), 1)
}

func testTwoInstances(t *testing.T, d *database) {
	w := newWorld()
	names := []string{"clean", "Clean", "other"}
	jobs := []testJob{d.newJob("* * * * *", names[0], nil), d.newJob("* * * * *", names[1], nil), d.newJob("*/2 * * * *", names[2], nil)}
	first := startInstance(t, d.first, w.clock(4*time.Second), 4, jobs[0], jobs[1], jobs[2])
	second := startInstance(t, d.second, w.clock(-5*time.Second), 4, jobs[0], jobs[1], jobs[2])

	const minutes = 8
	expected := []int{}
	for minute := 1; minute <= minutes; minute++ {
		expected = append(expected, minute)
		// The instances reach the time one after the other, and in the last rounds
		// at once.
		steps := []time.Duration{27 * time.Second, 9 * time.Second, 24 * time.Second}
		if minute > minutes/2 {
			steps = []time.Duration{36 * time.Second, 24 * time.Second}
		}
		for _, step := range steps {
			w.add(step)
			w.idle(t, d)
		}
	}
	assert.Equal(t, expected, jobs[0].minutes())
	assert.Equal(t, expected, jobs[1].minutes())
	assert.Equal(t, []int{2, 4, 6, 8}, jobs[2].minutes())
	assertNoErrors(t, first, second)
	assert.Empty(t, append(first.log.with("warn:"), second.log.with("warn:")...))

	last := jobs[0].all()[minutes-1].last
	assert.WithinDuration(t, start.Add((minutes-1)*time.Minute), last, 10*time.Second)
	assert.True(t, jobs[0].all()[0].last.IsZero())
}

func testJobIsLongerThanItsInterval(t *testing.T, d *database) {
	w, release := newWorld(), make(chan struct{}, 1)
	var running, overlaps atomic.Int64
	job := d.newJob("* * * * *", "long", func(ctx context.Context) error {
		if running.Add(1) > 1 {
			overlaps.Add(1)
		}
		defer running.Add(-1)
		return until(release)(ctx)
	})
	first := startInstance(t, d.first, w.clock(2*time.Second), 4, job)
	second := startInstance(t, d.second, w.clock(-2*time.Second), 4, job)
	skipped := func() int { return len(append(first.log.with("still goes on"), second.log.with("still goes on")...)) }

	w.add(time.Minute)
	w.until(t, func() bool { return len(job.all()) == 1 }, "first run")
	// Much longer than the lease.
	for minute := 1; minute <= 4; minute++ {
		for range 6 {
			lease := d.row(t, "long").LeaseUntil
			w.add(10 * time.Second)
			w.until(t, func() bool { return d.row(t, "long").LeaseUntil > lease }, "renewal")
		}
		w.until(t, func() bool { return skipped() == minute }, "skip %d", minute)
	}
	w.settle()
	assert.Equal(t, 4, skipped(), "one warning for each time")
	assert.Equal(t, "running", d.row(t, "long").State)

	release <- struct{}{}
	w.until(t, func() bool { return d.row(t, "long").State == "success" }, "end")
	release <- struct{}{}
	w.add(time.Minute)
	w.until(t, func() bool { return len(job.all()) == 2 }, "next run")
	w.settle()
	assert.Equal(t, []int{1, 6}, job.minutes())
	assert.Zero(t, overlaps.Load())
	assertNoErrors(t, first, second)
}

func testLostLease(t *testing.T, d *database) {
	w := newWorld()
	cause := make(chan error, 1)
	job := d.newJob("* * * * *", "lost", func(ctx context.Context) error {
		<-ctx.Done()
		cause <- context.Cause(ctx)
		return context.Cause(ctx)
	})
	i := startInstance(t, d.first, w.clock(0), 4, job)
	w.add(time.Minute)
	w.until(t, func() bool { return len(job.all()) == 1 }, "run")

	// The other instance keeps its result.
	d.exec(t, "lease = 'other'")
	w.until(t, func() bool { return len(cause) == 1 }, "cancel")
	assert.ErrorContains(t, <-cause, "another instance of the app has the job now")
	w.until(t, func() bool { return len(i.log.with("the result of the run is not stored")) == 1 }, "end")
	stored := d.row(t, "lost")
	assert.Equal(t, "other", stored.Lease)
	assert.Equal(t, "running", stored.State)
}

// brokenClient is a database that cannot be changed.
type brokenClient struct {
	db.Client

	calls *atomic.Int64
}

func (c brokenClient) Exec(context.Context, string, ...any) (sql.Result, error) {
	c.calls.Add(1)
	return nil, errors.New("no connection")
}

func testDatabaseIsNotReachable(t *testing.T, d *database) {
	w, release := newWorld(), make(chan struct{})
	canceled := make(chan error, 1)
	job := d.newJob("*/5 * * * *", "alone", func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			canceled <- context.Cause(ctx)
		case <-release:
		}
		return context.Cause(ctx)
	})
	i := startInstance(t, d.first, w.clock(0), 4, job)
	w.add(5 * time.Minute)
	w.until(t, func() bool { return len(job.all()) == 1 }, "run")
	broken := brokenClient{d.first, &atomic.Int64{}}
	i.setDB(broken)
	// On a busy machine, the last statement of the other client still runs.
	w.until(t, func() bool { return broken.calls.Load() > 0 }, "no connection")
	w.add(45 * time.Second)
	w.settle()
	assert.Empty(t, canceled)
	w.add(6 * time.Second)
	if d.config.Driver == "sqlite" {
		w.settle()
		// A long transaction of the run also looks like this.
		assert.Empty(t, canceled)
		i.setDB(d.first)
		close(release)
		w.until(t, func() bool { return d.row(t, "alone").State == "success" }, "end")
		return
	}

	w.until(t, func() bool { return len(canceled) == 1 }, "cancel")
	i.setDB(d.first)
	w.until(t, func() bool { return d.row(t, "alone").State == "failed" }, "end")
	assert.Contains(t, d.row(t, "alone").Error, "the database could not be reached for too long")

	// A scheduled time is tried again for a minute.
	i.setDB(broken)
	w.add(5*time.Minute - 51*time.Second)
	w.until(t, func() bool { return len(i.log.with("the state cannot be read or changed: no connection")) == 1 }, "error")
	close(release)
	i.setDB(d.first)
	w.add(5 * time.Second)
	w.until(t, func() bool { return d.row(t, "alone").State == "success" }, "second run")
	assert.Equal(t, []int{5, 10}, job.minutes())
}

func testErrorsOfJobs(t *testing.T, d *database) {
	w := newWorld()
	var next atomic.Value
	job := d.newJob("* * * * *", "errors", func(context.Context) error {
		switch err := next.Load().(type) {
		case error:
			return err
		default:
			panic("own panic")
		}
	})
	i := startInstance(t, d.first, w.clock(0), 4, job)
	for n, test := range []struct {
		value  any
		stored func(string) bool
	}{
		{errors.New("own error\x00\xff"), func(s string) bool { return s == "own error\uFFFD" }},
		{errors.New("a" + strings.Repeat("\U0001F600", 1000)), func(s string) bool {
			return len(s) == 1021 && strings.HasSuffix(s, "\U0001F600")
		}},
		{"panic", func(s string) bool { return strings.HasPrefix(s, "panic: own panic") && len(s) <= 1024 }},
	} {
		next = atomic.Value{}
		next.Store(test.value)
		w.add(time.Minute)
		w.until(t, func() bool { return len(i.log.with("error: plugin errors-of-jobs: job errors: ")) == n+1 }, "error %d", n)
		w.until(t, func() bool { return d.row(t, "errors").FinishedAt > 0 }, "end")
		stored := d.row(t, "errors")
		assert.Equal(t, "failed", stored.State)
		assert.True(t, test.stored(stored.Error), "%q", stored.Error)
		assert.Zero(t, stored.LastSuccessAt)
		assert.Zero(t, stored.LeaseUntil)
	}
}

func testPlacesForJobs(t *testing.T, d *database) {
	w, release := newWorld(), make(chan struct{})
	var running, most atomic.Int64
	block := func(ctx context.Context) error {
		most.Store(max(most.Load(), running.Add(1)))
		defer running.Add(-1)
		return until(release)(ctx)
	}
	slow := d.newJob("5 3 * * *", "slow", block)
	// It waits for the place of the slow one.
	daily, often := d.newJob("6 3 * * *", "daily", nil), d.newJob("6-8 3 * * *", "often", nil)
	first := startInstance(t, d.first, w.clock(0), 1, slow, daily, often)
	w.add(5 * time.Minute)
	w.until(t, func() bool { return len(slow.all()) == 1 }, "slow")
	w.clocks[0].idle.Add(1) // for the lease
	for range 5 {           // until 3:10
		w.add(time.Minute)
		w.idle(t, d, "slow")
	}
	assert.Empty(t, daily.all())
	assert.Empty(t, often.all())
	assert.Len(t, first.log.with("job often: the scheduled time 2026-05-04T03:06:00Z is skipped, because 1 other jobs ran"), 1)
	assert.Len(t, first.log.with("job often: the scheduled time"), 2)
	assert.Empty(t, first.log.with("job daily"))

	// Late, but not lost.
	close(release)
	w.until(t, func() bool { return len(daily.all()) == 1 && len(often.all()) == 1 }, "waiting jobs")
	assert.Equal(t, []int{6}, daily.minutes())
	assert.Equal(t, []int{8}, often.minutes())
	assert.Equal(t, int64(1), most.Load())
	assertNoErrors(t, first)
}

// An instance with a free place runs what waits in another one.
func testPlaceInOtherInstance(t *testing.T, d *database) {
	w, release := newWorld(), make(chan struct{})
	slow := d.newJob("1 3 * * *", "slow", until(release))
	quick, same := d.newJob("2-9 * * * *", "quick", nil), d.newJob("2-9 * * * *", "quick", nil)
	first := startInstance(t, d.first, w.clock(0), 1, slow, quick)
	w.add(time.Minute)
	w.until(t, func() bool { return len(slow.all()) == 1 }, "slow")
	w.clocks[0].idle.Add(1) // for the lease
	second := startInstance(t, d.second, w.clock(0), 1, same)
	for minute := 1; minute <= 3; minute++ {
		w.add(time.Minute)
		w.idle(t, d, "slow")
		assert.Len(t, same.all(), minute)
	}
	w.until(t, func() bool { return d.row(t, "quick").State == "success" }, "end")
	close(release)
	w.settle()
	assert.Empty(t, quick.all())
	assert.Empty(t, append(first.log.with("warn:"), second.log.with("warn:")...))
}

func testTimesWithoutAnInstance(t *testing.T, d *database) {
	w, job := newWorld(), d.newJob("*/10 * * * *", "missed", nil)
	i := startInstance(t, d.first, w.clock(0), 4, job)
	w.settle()
	assert.Empty(t, job.all(), "3:00 was before the start")

	// The computer sleeps for hours.
	w.add(3 * time.Hour)
	w.until(t, func() bool { return len(i.log.with("the scheduled time 2026-05-04T03:10:00Z has passed")) == 1 }, "warning")
	w.settle()
	assert.Empty(t, job.all())
	w.add(10 * time.Minute)
	w.until(t, func() bool { return len(job.all()) == 1 }, "run")
	assert.Equal(t, []int{190}, job.minutes())

	// A clock that was wrong does not stop the job until then.
	w.until(t, func() bool { return d.row(t, "missed").State == "success" }, "end")
	d.exec(t, "due_at = 4000000000000")
	w.add(10 * time.Minute)
	w.until(t, func() bool { return len(job.all()) == 2 }, "run after the wrong clock")
}

// stopContext tells when Stop waits for the runs. Before that, a new run can begin.
type stopContext struct {
	context.Context

	waits func()
}

func (c stopContext) Done() <-chan struct{} {
	c.waits()
	return c.Context.Done()
}

func testStop(t *testing.T, d *database) {
	w, release := newWorld(), make(chan struct{})
	quick := d.newJob("* * * * *", "quick", until(release))
	blocked := d.newJob("* * * * *", "blocked", func(ctx context.Context) error { <-ctx.Done(); return context.Cause(ctx) })
	i := startInstance(t, d.first, w.clock(0), 4, quick, blocked)
	w.add(time.Minute)
	w.until(t, func() bool { return len(quick.all()) == 1 && len(blocked.all()) == 1 }, "runs")

	ctx, cancel := context.WithCancel(t.Context())
	stopped, waits := make(chan struct{}), make(chan struct{})
	go func() {
		i.Stop(stopContext{ctx, sync.OnceFunc(func() { close(waits) })})
		close(stopped)
	}()
	<-waits
	// The runs have time until the context ends, but no more begin.
	w.add(time.Minute)
	w.settle()
	close(release)
	w.until(t, func() bool { return d.row(t, "quick").State == "success" }, "quick job")
	assert.Equal(t, "running", d.row(t, "blocked").State)
	assert.Empty(t, stopped)
	cancel()
	select {
	case <-stopped:
	case <-time.After(20 * time.Second):
		t.Fatal("no end")
	}
	stored := d.row(t, "blocked")
	assert.Equal(t, "failed", stored.State)
	assert.Contains(t, stored.Error, "the app was shut down")
	assert.Zero(t, stored.LeaseUntil)
	assert.Equal(t, []int{1}, quick.minutes())

	// Another instance does not have to wait for the end of a lease.
	startInstance(t, d.second, w.clock(0), 4, d.newJob("* * * * *", "quick", nil))
	w.add(time.Minute)
	w.until(t, func() bool { return d.row(t, "quick").ScheduledAt == start.Add(3*time.Minute).UnixMilli() }, "other instance")
}

// The app does not wait for a database that is gone.
func testStopWithoutDatabase(t *testing.T, d *database) {
	w := newWorld()
	job := d.newJob("* * * * *", "alone", until(nil))
	i := startInstance(t, d.first, w.clock(0), 4, job)
	w.add(time.Minute)
	w.until(t, func() bool { return len(job.all()) == 1 }, "run")
	i.setDB(brokenClient{d.first, &atomic.Int64{}})

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	begin := time.Now()
	i.Stop(ctx)
	assert.Less(t, time.Since(begin), 2*time.Second)
	assert.Len(t, i.log.with("the result of the run cannot be stored: no connection"), 1)
}

package job

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/stretchr/testify/assert"
)

// lateClient lets another instance change the row between the query of an instance and
// its next statement.
type lateClient struct {
	db.Client

	before func()
}

func (c *lateClient) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if before := c.before; before != nil {
		c.before = nil
		before()
	}

	return c.Client.Exec(ctx, query, args...)
}

func testChangeAfterTheQuery(t *testing.T, d *database) {
	w := newWorld()
	job := d.newJob("* * * * *", "late", nil)
	i := startInstance(t, d.first, w.clock(0), 4, job)
	w.add(time.Minute)
	w.idle(t, d)
	assert.Equal(t, []int{1}, job.minutes())

	// Somebody starts the job in the other instance.
	at := func(minute int) int64 { return start.Add(time.Duration(minute) * time.Minute).UnixMilli() }
	i.setDB(&lateClient{d.first, func() {
		d.exec(t, fmt.Sprintf("lease = 'other', state = 'running', lease_until = %d", at(6)))
	}})
	w.add(time.Minute)
	w.idle(t, d, "late")
	assert.Equal(t, []int{1}, job.minutes(), "two runs at the same time")
	assert.Equal(t, "other", d.row(t, "late").Lease)
	assert.Len(t, i.log.with("still goes on"), 1)

	// The other instance skips the next time and warns about it.
	i.setDB(&lateClient{d.first, func() { d.exec(t, fmt.Sprintf("due_at = %d", at(3))) }})
	w.add(time.Minute)
	w.idle(t, d, "late")
	assert.Len(t, i.log.with("still goes on"), 1)

	// The other instance runs the next time and is fast.
	d.exec(t, "lease = '', state = 'success', lease_until = 0")
	i.setDB(&lateClient{d.first, func() { d.exec(t, fmt.Sprintf("due_at = %d", at(4))) }})
	w.add(time.Minute)
	w.idle(t, d)
	assert.Equal(t, []int{1}, job.minutes(), "a second run for the same time")
	assertNoErrors(t, i)
}

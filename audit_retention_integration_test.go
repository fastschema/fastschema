package fastschema_test

import (
	"context"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAuditRetentionPurge seeds old + recent activity rows and verifies the
// retention cleanup deletes only rows past the cutoff.
func TestAuditRetentionPurge(t *testing.T) {
	clearEnvs(t)
	config := &fs.Config{HideResourcesInfo: true, Dir: t.TempDir()}
	app, err := fastschema.New(config)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, app.Shutdown()) })

	ctx := context.Background()
	client := app.DB()

	// Seed directly on the activity schema (hard-skipped, so this does not
	// recurse). One old row (200 days), one fresh row.
	oldTime := time.Now().UTC().AddDate(0, 0, -200)
	freshTime := time.Now().UTC()

	_, err = db.Create[*fs.Activity](ctx, client, entity.New().
		Set("action", "create").Set("schema_name", "category").
		Set("record_id", "old-1").Set("created_at", oldTime))
	require.NoError(t, err)

	_, err = db.Create[*fs.Activity](ctx, client, entity.New().
		Set("action", "create").Set("schema_name", "category").
		Set("record_id", "fresh-1").Set("created_at", freshTime))
	require.NoError(t, err)

	// Purge rows older than 90 days.
	app.Services().Activity().PurgeExpired(ctx, 90)

	remaining, err := db.Builder[*fs.Activity](client).Get(ctx)
	require.NoError(t, err)

	var hasOld, hasFresh bool
	for _, r := range remaining {
		switch r.RecordID {
		case "old-1":
			hasOld = true
		case "fresh-1":
			hasFresh = true
		}
	}

	assert.False(t, hasOld, "expired row must be purged")
	assert.True(t, hasFresh, "fresh row must be kept")
}

// TestAuditDisabledNoCapture verifies that with audit disabled, mutations
// produce no activity rows.
func TestAuditDisabledNoCapture(t *testing.T) {
	clearEnvs(t)
	disabled := false
	config := &fs.Config{
		HideResourcesInfo: true,
		Dir:               t.TempDir(),
		AuditConfig:       &fs.AuditConfig{Enabled: &disabled},
	}
	app, err := fastschema.New(config)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, app.Shutdown()) })

	ctx := context.Background()
	client := app.DB()

	_, err = db.Create[*fs.Role](ctx, client,
		entity.New().Set("name", "no_audit_role").Set("description", "x"))
	require.NoError(t, err)

	rows, err := db.Builder[*fs.Activity](client).Get(ctx)
	require.NoError(t, err)
	assert.Empty(t, rows, "audit disabled -> no activity rows captured")
}

func TestAuditRetentionPurgeWithSoftDeletes(t *testing.T) {
	clearEnvs(t)
	app, err := fastschema.New(&fs.Config{
		HideResourcesInfo: true,
		Dir:               t.TempDir(),
		DBConfig:          &db.Config{Driver: "sqlite", UseSoftDeletes: true},
	})
	require.NoError(t, err)
	defer func() { require.NoError(t, app.Shutdown()) }()

	ctx := context.Background()
	for i := range 3 {
		_, err = db.Create[*fs.Activity](ctx, app.DB(), entity.New().
			Set("action", "create").Set("record_id", "row").
			Set("created_at", time.Now().UTC().AddDate(0, 0, -200*i)))
		require.NoError(t, err)
	}
	app.Services().Activity().PurgeExpired(ctx, 90)

	rows, err := app.DB().Query(ctx, "SELECT id FROM _activities WHERE record_id = 'row'")
	require.NoError(t, err)
	assert.Len(t, rows, 1)
}

func TestAuditRetentionPurgeInBatches(t *testing.T) {
	clearEnvs(t)
	largest := 0
	app, err := fastschema.New(&fs.Config{
		HideResourcesInfo: true,
		Dir:               t.TempDir(),
		Hooks: &fs.Hooks{DBHooks: &db.Hooks{PostDBDelete: []db.PostDBDelete{func(
			_ context.Context, _ *schema.Schema, _ *[]*db.Predicate, rows []*entity.Entity, _ int,
		) error {
			largest = max(largest, len(rows))
			return nil
		}}}},
	})
	require.NoError(t, err)
	defer func() { require.NoError(t, app.Shutdown()) }()

	ctx := context.Background()
	_, err = app.DB().Exec(ctx, `INSERT INTO _activities (id, record_id, created_at)
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 2500)
		SELECT printf('%08x-0000-7000-8000-000000000000', i), 'old', ? FROM n`, time.Now().UTC().AddDate(0, 0, -200))
	require.NoError(t, err)
	app.Services().Activity().PurgeExpired(ctx, 90)

	count, err := db.Builder[*fs.Activity](app.DB()).Where(db.EQ("record_id", "old")).Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, count)
	assert.Equal(t, 1000, largest)
}

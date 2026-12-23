package fastschema_test

import (
	"context"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Expired sessions and old audit rows are removed, however the app is served.
func TestCleanupOfAnAppWithHTTPAdaptor(t *testing.T) {
	ctx := context.Background()
	start := func(t *testing.T, create func(client db.Client), count func(client db.Client) (int, error)) {
		clearEnvs(t)
		app, err := fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: t.TempDir()})
		require.NoError(t, err)
		shutdownAfter(t, app)
		create(app.DB())
		for range 2 { // It can be called more than once.
			_, err := app.HTTPAdaptor()
			require.NoError(t, err)
		}
		assert.Eventually(t, func() bool {
			left, err := count(app.DB()) // SQLite can be locked by the cleanup.
			return err == nil && left == 1
		}, 10*time.Second, 200*time.Millisecond)
	}

	t.Run("sessions", func(t *testing.T) {
		start(t, func(client db.Client) {
			for _, expiresIn := range []time.Duration{-time.Hour, time.Hour} {
				_, err := db.Create[*fs.Session](ctx, client, entity.New(uuid.New()).
					Set("user_id", uuid.New()).Set("status", "active").Set("expires_at", time.Now().Add(expiresIn)))
				require.NoError(t, err)
			}
		}, func(client db.Client) (int, error) {
			return db.Builder[*fs.Session](client).Count(ctx)
		})
	})

	t.Run("audit rows", func(t *testing.T) {
		start(t, func(client db.Client) {
			for _, age := range []int{0, -200} {
				_, err := db.Create[*fs.Activity](ctx, client, entity.New().Set("action", "create").
					Set("record_id", "row").Set("created_at", time.Now().UTC().AddDate(0, 0, age)))
				require.NoError(t, err)
			}
		}, func(client db.Client) (int, error) {
			return db.Builder[*fs.Activity](client).Where(db.EQ("record_id", "row")).Count(ctx)
		})
	})
}

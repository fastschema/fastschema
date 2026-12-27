package webhookservice

import (
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func storedDeliveries(t *testing.T, app *testApp) []*fs.WebhookDelivery {
	t.Helper()
	stored, err := db.Builder[*fs.WebhookDelivery](app.client).Order("id").Get(t.Context())
	require.NoError(t, err)
	return stored
}

// To give messages back must not wait for a bulk change, because the results of the other
// batches would wait longer than the lease.
func TestResultsWaitTogether(t *testing.T) {
	ws, app := newTestService(t, fs.WebhookConfig{})
	hook := app.createWebhook(t, "https://a.example/")
	ws.Refresh(t.Context())
	const count = 2*maxResults + 1 // more than one transaction
	require.NoError(t, db.WithTx(app.client, t.Context(), func(tx db.Client) error {
		for range count {
			if _, err := db.Builder[*entity.Entity](tx, "note").Create(t.Context(), entity.New().Set("title", "one")); err != nil {
				return err
			}
		}
		return nil
	}))
	deliveries, err := claim(t.Context(), app.client, hook.ID, count, time.Minute)
	require.NoError(t, err)
	require.Len(t, deliveries, count)

	end := beginBulkChange(ws)
	s := newSender(ws)
	released := make(chan struct{})
	go func() {
		defer close(released)
		for _, delivery := range deliveries {
			s.release([]*fs.WebhookDelivery{delivery})
		}
	}()
	select {
	case <-released:
	case <-time.After(maxBulkWait / 2):
		t.Error("release waits for the bulk change")
	}
	for _, delivery := range storedDeliveries(t, app) {
		assert.NotEmpty(t, delivery.Lease, "the write waits")
	}
	end()
	<-released
	s.results.close()
	for _, delivery := range storedDeliveries(t, app) {
		assert.Empty(t, delivery.Lease)
		assert.Zero(t, delivery.Attempts)
	}
}

// Messages that are given back can be sent at once, but only when that is stored.
func TestReleaseWakesSender(t *testing.T) {
	ws, app := newTestService(t, fs.WebhookConfig{})
	hook := app.createWebhook(t, "https://a.example/")
	ws.Refresh(t.Context())
	pendingNotes(t, app, 2)
	deliveries, err := claim(t.Context(), app.client, hook.ID, 2, time.Minute)
	require.NoError(t, err)
	require.Len(t, deliveries, 2)
	end := beginBulkChange(ws)
	s := newSender(ws)
	ws.sender = s
	s.release(deliveries)
	time.Sleep(2 * resultDelay)
	assert.Empty(t, s.wake, "they are not stored yet")
	end()
	s.results.close()
	assert.Len(t, s.wake, 1)
}

package webhookservice

import (
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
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
	pendingNotes(t, app, 8)
	deliveries, err := claim(t.Context(), app.client, hook.ID, 8, time.Minute)
	require.NoError(t, err)
	require.Len(t, deliveries, 8)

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

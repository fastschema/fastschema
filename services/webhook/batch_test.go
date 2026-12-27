package webhookservice

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A receiver with problems must not get many messages one after the other.
func TestFailingWebhookGetsNoBatches(t *testing.T) {
	ws, app := newTestService(t, fs.WebhookConfig{})
	hook := app.createWebhook(t, "https://a.example/")
	ws.Refresh(t.Context())
	pendingNotes(t, app, 10)
	s := newSender(ws)
	defer s.results.close()
	s.setBatchSize(hook.ID, 50)

	for _, step := range []struct{ failures, requests, deliveries int }{
		{1, maxRequestsPerWebhook, maxRequestsPerWebhook},
		{failingAfter, maxRequestsIfFailing, maxRequestsIfFailing},
		{0, maxRequestsPerWebhook, 10 - maxRequestsPerWebhook - maxRequestsIfFailing},
	} {
		app.set(t, fs.WebhookTable, func(u *sql.UpdateBuilder) { u.Set("failures", step.failures) })
		c, err := s.claim(t.Context(), waitLimit(), hook.ID)
		require.NoError(t, err)
		assert.Equal(t, step.requests, c.requests, "%d failures", step.failures)
		assert.Len(t, c.deliveries, step.deliveries, "%d failures", step.failures)
	}
}

// The rest of a batch must not wait for the end of the lease.
func TestBatchEndsEarly(t *testing.T) {
	for _, name := range []string{"time", "shutdown"} {
		t.Run(name, func(t *testing.T) {
			ws, app := newTestService(t, fs.WebhookConfig{})
			s := newSender(ws)
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				requests.Add(1)
				if name == "shutdown" {
					s.stop()
				} else {
					time.Sleep(s.batchTime)
				}
			}))
			defer server.Close()
			if name == "time" {
				s.batchTime = 500 * time.Millisecond
			}
			hook := app.createWebhook(t, server.URL)
			ws.Refresh(t.Context())
			pendingNotes(t, app, 3)
			deliveries, err := claim(t.Context(), app.client, hook.ID, 3, time.Minute)
			require.NoError(t, err)
			require.Len(t, deliveries, 3)
			s.begin(hook.ID)
			s.send(hook, deliveries, 0)
			s.results.close()

			assert.Equal(t, int64(1), requests.Load())
			states := map[string]int{}
			for _, delivery := range storedDeliveries(t, app) {
				assert.Empty(t, delivery.Lease)
				states[delivery.Status]++
				if delivery.Status == statusPending {
					assert.Zero(t, delivery.Attempts)
					assert.LessOrEqual(t, delivery.NextAttemptAt, time.Now().UnixMilli(), "due at once")
				}
			}
			assert.Equal(t, map[string]int{statusSuccess: 1, statusPending: 2}, states)
		})
	}
}

// Another instance has the messages after the lease has ended.
func TestBatchWithoutLease(t *testing.T) {
	url, requests := countRequests(t)
	ws, app := newTestService(t, fs.WebhookConfig{})
	hook := app.createWebhook(t, url)
	ws.Refresh(t.Context())
	pendingNotes(t, app, 2)
	deliveries, err := claim(t.Context(), app.client, hook.ID, 2, time.Minute)
	require.NoError(t, err)
	require.Len(t, deliveries, 2)
	app.set(t, fs.WebhookDeliveryTable, func(u *sql.UpdateBuilder) { u.Set("lease", "other").Set("attempts", 5) })

	s := newSender(ws)
	s.begin(hook.ID)
	s.send(hook, deliveries, 0)
	s.release(deliveries)
	s.results.close()
	assert.Zero(t, requests.Load())
	for _, delivery := range storedDeliveries(t, app) {
		assert.Equal(t, "other", delivery.Lease)
		assert.Equal(t, int64(5), delivery.Attempts)
	}
}

// A webhook that somebody has turned off keeps that state.
func TestTurnOffAfterUser(t *testing.T) {
	ws, app := newTestService(t, fs.WebhookConfig{})
	hook := app.createWebhook(t, "https://a.example/")
	app.set(t, fs.WebhookTable, func(u *sql.UpdateBuilder) { u.Set("active", false) })
	require.NoError(t, ws.turnOff(t.Context(), hook, "it does not work"))
	assert.Empty(t, app.webhook(t, hook.ID).DisabledReason)
}

// The sender itself looks for webhooks with too many waiting messages.
func TestSenderTurnsOffBacklogs(t *testing.T) {
	ws, app := newTestService(t, fs.WebhookConfig{})
	ws.maxPending = 2
	hook := app.createWebhook(t, "https://a.example/")
	ws.Refresh(t.Context())
	pendingNotes(t, app, 3)
	ws.Start()
	defer ws.Stop(t.Context())
	assert.Eventually(t, func() bool { return !app.webhook(t, hook.ID).Active }, patience, 10*time.Millisecond)
	assert.Contains(t, app.webhook(t, hook.ID).DisabledReason, "More than 2 messages were waiting")
}

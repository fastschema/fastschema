package webhookservice

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/outbound"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/pkg/webhook"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testApp struct {
	client db.Client
	log    *logger.MockLogger
	key    string
}

func (a *testApp) DB() db.Client         { return a.client }
func (a *testApp) Logger() logger.Logger { return a.log }
func (a *testApp) Key() string           { return a.key }

const noteSchema = `{"name": "note", "namespace": "notes", "label_field": "title", "fields": [
	{"type": "string", "name": "title", "label": "Title"},
	{"type": "string", "name": "broken", "label": "Broken", "optional": true, "getter": "$args.Entity.Get('title') == 'bad' ? $context.Value('x') + 5 : $undefined"}
]}`

func newTestService(t *testing.T, config fs.WebhookConfig) (*WebhookService, *testApp) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, utils.WriteFile(dir+"/note.json", noteSchema))
	hooks := &db.Hooks{}
	client, err := entdbadapter.NewTestClient(
		t.TempDir(), utils.Must(schema.NewBuilderFromDir(dir, fs.SystemSchemaTypes...)), func() *db.Hooks { return hooks },
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	app := &testApp{client: client, log: logger.CreateMockLogger(true), key: strings.Repeat("k", 32)}
	service := New(app)
	config.Enabled = true
	service.Configure(&config, outbound.New(outbound.Config{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}))
	hooks.Recorders = []db.MutationRecorder{service}
	return service, app
}

func (a *testApp) createWebhook(t *testing.T, url string) *fs.Webhook {
	t.Helper()
	created, err := db.Create[*fs.Webhook](t.Context(), a.client, entity.New().
		Set("name", "hook").Set("url", url).Set("active", true).Set("schemas", []string{"note"}).Set("events", contentEvents).
		Set("secret", utils.Must(utils.Encrypt(utils.Must(webhook.NewSecret()), a.key))))
	require.NoError(t, err)
	return a.webhook(t, created.ID)
}

func (a *testApp) webhook(t *testing.T, id uuid.UUID) *fs.Webhook {
	t.Helper()
	webhooks, err := webhooksWithSecrets(t.Context(), a.client, db.EQ("id", id))
	require.NoError(t, err)
	require.Len(t, webhooks, 1)
	return webhooks[0]
}

func (a *testApp) set(t *testing.T, table string, set func(*sql.UpdateBuilder)) {
	t.Helper()
	update := sql.Dialect(a.client.Dialect()).Update(table)
	set(update)
	_, err := exec(t.Context(), a.client, update)
	require.NoError(t, err)
}

func TestRetryDelay(t *testing.T) {
	total := time.Duration(0)
	for attempt, want := range []time.Duration{
		10 * time.Second, 30 * time.Second, 90 * time.Second, 270 * time.Second, 810 * time.Second,
		2430 * time.Second, 7290 * time.Second, 21870 * time.Second, 12 * time.Hour,
	} {
		total += want
		for range 50 {
			assert.InDelta(t, want.Seconds(), retryDelay(int64(attempt+1), 0).Seconds(), want.Seconds()*0.21)
		}
	}
	assert.InDelta(t, 21, total.Hours(), 1)
	assert.LessOrEqual(t, retryDelay(1_000_000, 0), maxDelay*6/5)
	assert.Equal(t, time.Hour, retryDelay(1, time.Hour))
	assert.Equal(t, maxDelay, retryDelay(1, 1000*time.Hour))
	assert.NotEqual(t, retryDelay(5, 0), retryDelay(5, 0), "the delays must differ")
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for value, want := range map[string]time.Duration{
		"": 0, "120": 2 * time.Minute, "-5": 0, "x": 0, "99999999999999": maxDelay,
		"Thu, 01 Jan 2026 00:01:00 GMT": time.Minute, "Thu, 01 Jan 2015 00:01:00 GMT": 0,
	} {
		assert.Equal(t, want, parseRetryAfter(http.Header{"Retry-After": {value}}, now), value)
	}
}

func TestPlainText(t *testing.T) {
	assert.Equal(t, "a\nb\tc", plainText([]byte("a\x00\r\nb\tc\x1b\xff\xe6\xb8")))
}

func TestFirstID(t *testing.T) {
	id, err := newID()
	require.NoError(t, err)
	created := idTime(id)
	assert.WithinDuration(t, time.Now(), created, time.Second)
	assert.Negative(t, compareIDs(firstID(created.Add(-time.Millisecond)), id))
	assert.Positive(t, compareIDs(firstID(created.Add(time.Millisecond)), id))
	assert.Equal(t, uuid.Version(7), firstID(created).Version())
}

// Only failures for days turn a webhook off.
func TestTurnOffAfterFailures(t *testing.T) {
	status := http.StatusInternalServerError
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer server.Close()
	ws, app := newTestService(t, fs.WebhookConfig{MaxAttempts: 100})
	hook := app.createWebhook(t, server.URL)
	ws.Refresh(t.Context())
	_, err := db.Builder[*entity.Entity](app.client, "note").Create(t.Context(), entity.New().Set("title", "one"))
	require.NoError(t, err)
	attempt := func() *fs.Webhook {
		app.set(t, fs.WebhookDeliveryTable, func(u *sql.UpdateBuilder) {
			u.Set("next_attempt_at", 1).Set("status", statusPending)
		})
		deliveries, err := claim(t.Context(), app.client, hook.ID, 5, time.Minute)
		require.NoError(t, err)
		require.Len(t, deliveries, 1)
		ws.attempt(t.Context(), app.webhook(t, hook.ID), deliveries[0])
		return app.webhook(t, hook.ID)
	}
	setFailures := func(failures int, since time.Duration) {
		app.set(t, fs.WebhookTable, func(u *sql.UpdateBuilder) {
			u.Set("failures", failures).Set("failing_since", time.Now().Add(-since).UnixMilli())
		})
	}

	current := attempt()
	assert.Equal(t, int64(1), current.Failures)
	assert.WithinDuration(t, time.Now(), time.UnixMilli(current.FailingSince), time.Minute)
	setFailures(50, 4*24*time.Hour)
	assert.True(t, attempt().Active, "not long enough")
	setFailures(5, 30*24*time.Hour)
	assert.True(t, attempt().Active, "not often enough")

	setFailures(50, 6*24*time.Hour)
	status = http.StatusNoContent
	current = attempt()
	assert.True(t, current.Active)
	assert.Zero(t, current.Failures+current.FailingSince, "a success counts")

	status = http.StatusInternalServerError
	setFailures(9, 6*24*time.Hour)
	current = attempt()
	assert.False(t, current.Active)
	assert.Contains(t, current.DisabledReason, "All 10 attempts since")
	assert.Contains(t, current.DisabledReason, "status 500")
	assert.Contains(t, app.log.Last().String(), "is turned off")
	assert.Empty(t, ws.subscribers("note", contentEvents[0]))
}

func TestCleanup(t *testing.T) {
	ws, app := newTestService(t, fs.WebhookConfig{})
	on, off := app.createWebhook(t, "https://a.example/"), app.createWebhook(t, "https://b.example/")
	app.set(t, fs.WebhookTable, func(u *sql.UpdateBuilder) { u.Set("active", false).Where(sql.EQ("id", off.ID)) })
	now := time.Now()
	old := now.Add(-15 * 24 * time.Hour)
	kept, all := []uuid.UUID{}, 0
	add := func(webhook uuid.UUID, created time.Time, status string, finished int64, keep bool) {
		id := firstID(created)
		id[15] = byte(all)
		all++
		if keep {
			kept = append(kept, id)
		}
		require.NoError(t, insertDeliveries(t.Context(), app.client, &fs.WebhookDelivery{
			ID: id, WebhookID: webhook, Event: "content.create", Status: status, FinishedAt: finished,
		}))
	}
	add(on.ID, old, statusSuccess, old.UnixMilli(), false)
	add(on.ID, old, statusFailed, old.UnixMilli(), false)
	add(on.ID, old, statusSuccess, now.UnixMilli(), true) // sent again
	add(on.ID, old, statusPending, 0, true)
	add(off.ID, old, statusPending, 0, false)
	add(off.ID, now, statusPending, 0, true)
	add(uuid.New(), now, statusPending, 0, false) // of a deleted webhook

	for i, webhook := range []*fs.Webhook{on, off} {
		app.set(t, fs.WebhookTable, func(u *sql.UpdateBuilder) {
			u.Set("previous_secret", "old").Set("previous_until", now.Add(time.Duration(2*i-1)*time.Hour).UnixMilli()).
				Where(sql.EQ("id", webhook.ID))
		})
	}
	require.NoError(t, ws.cleanup(t.Context(), now))
	left, err := db.Builder[*fs.WebhookDelivery](app.client).Get(t.Context())
	require.NoError(t, err)
	assert.ElementsMatch(t, kept, utils.Map(left, func(d *fs.WebhookDelivery) uuid.UUID { return d.ID }))
	assert.Empty(t, app.webhook(t, on.ID).PreviousSecret)
	assert.Equal(t, "old", app.webhook(t, off.ID).PreviousSecret)

	ws.config.RetentionDays = -1
	require.NoError(t, ws.cleanup(t.Context(), now.AddDate(10, 0, 0)))
	left, err = db.Builder[*fs.WebhookDelivery](app.client).Get(t.Context())
	require.NoError(t, err)
	assert.Len(t, left, len(kept), "a negative retention keeps everything")
}

func TestPreviousSecretExpires(t *testing.T) {
	ws, app := newTestService(t, fs.WebhookConfig{})
	hook := app.createWebhook(t, "https://a.example/")
	hook.PreviousSecret, hook.PreviousUntil = hook.Secret, time.Now().Add(time.Minute).UnixMilli()
	secrets, err := ws.secrets(hook, time.Now())
	require.NoError(t, err)
	assert.Len(t, secrets, 2)
	secrets, err = ws.secrets(hook, time.Now().Add(2*time.Minute))
	require.NoError(t, err)
	assert.Len(t, secrets, 1)

	app.key = strings.Repeat("x", 32)
	_, err = ws.secrets(hook, time.Now())
	assert.ErrorContains(t, err, "rotate the secret")
}

// The mutation counts, even if its record cannot be read.
func TestEventOfUnreadableRecord(t *testing.T) {
	ws, app := newTestService(t, fs.WebhookConfig{})
	app.createWebhook(t, "https://a.example/")
	ws.Refresh(t.Context())
	model := utils.Must(app.client.Model("note"))
	id, err := model.Create(t.Context(), entity.New().Set("title", "bad"))
	require.NoError(t, err)
	deliveries, err := db.Builder[*fs.WebhookDelivery](app.client).Get(t.Context())
	require.NoError(t, err)
	require.Len(t, deliveries, 1)
	assert.Equal(t, idText(id), deliveries[0].RecordID)
	assert.Contains(t, deliveries[0].Payload, `"data":{"id":"`+idText(id)+`"},"truncated":true`)
}

func idText(id any) string { return id.(uuid.UUID).String() }

// Too many waiting messages turn a webhook off, but only those since it was turned on.
func TestTurnOffBacklogs(t *testing.T) {
	ws, app := newTestService(t, fs.WebhookConfig{})
	ws.maxPending = 3
	hook, other := app.createWebhook(t, "https://a.example/"), app.createWebhook(t, "https://b.example/")
	add := func(webhook uuid.UUID, created time.Time, status string) {
		id := firstID(created)
		copy(id[9:], utils.Must(uuid.New().MarshalBinary()))
		require.NoError(t, insertDeliveries(t.Context(), app.client, &fs.WebhookDelivery{ID: id, WebhookID: webhook, Event: "content.create", Status: status}))
	}
	check := func(id uuid.UUID) *fs.Webhook {
		require.NoError(t, ws.turnOffBacklogs(t.Context()))
		return app.webhook(t, id)
	}
	now := time.Now()
	for range 3 {
		add(hook.ID, now, statusPending)
		add(hook.ID, now, statusSuccess)
	}
	assert.True(t, check(hook.ID).Active, "the limit is not exceeded")
	add(hook.ID, now, statusPending)
	ws.Refresh(t.Context())
	require.Len(t, ws.subscribers("note", contentEvents[0]), 2)
	current := check(hook.ID)
	assert.False(t, current.Active)
	assert.Contains(t, current.DisabledReason, "More than 3 messages were waiting")
	assert.Contains(t, app.log.Last().String(), "is turned off. More than 3 messages")
	assert.Equal(t, []uuid.UUID{other.ID}, ws.subscribers("note", contentEvents[0]))
	assert.True(t, app.webhook(t, other.ID).Active)

	app.set(t, fs.WebhookTable, func(u *sql.UpdateBuilder) {
		u.Set("active", true).Set("activated_at", now.Add(time.Second).UnixMilli())
	})
	assert.True(t, check(hook.ID).Active, "the old messages can be sent now")
	for range 4 {
		add(hook.ID, now.Add(2*time.Second), statusPending)
	}
	assert.False(t, check(hook.ID).Active)
}

// The rest of a batch is given back as if it had not been claimed.
func TestBatchEndsWithFailure(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests++; requests == 2 {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	ws, app := newTestService(t, fs.WebhookConfig{})
	hook := app.createWebhook(t, server.URL)
	ws.Refresh(t.Context())
	for range 5 {
		_, err := db.Builder[*entity.Entity](app.client, "note").Create(t.Context(), entity.New().Set("title", "one"))
		require.NoError(t, err)
	}
	s := &sender{
		service: ws, ctx: t.Context(), abortCtx: t.Context(), wake: make(chan struct{}, 1), results: newResultWriter(t.Context(), ws),
		running: map[uuid.UUID]int{}, sizes: map[uuid.UUID]int{hook.ID: 50}, served: map[uuid.UUID]uint64{},
	}
	deliveries, err := claim(t.Context(), app.client, hook.ID, 5, time.Minute)
	require.NoError(t, err)
	require.Len(t, deliveries, 5)
	s.begin(hook.ID)
	s.send(hook, deliveries, 0)
	s.results.close()

	assert.Equal(t, 2, requests)
	assert.Equal(t, 1, s.batchSize(hook))
	counts := map[string]int{}
	stored, err := db.Builder[*fs.WebhookDelivery](app.client).Get(t.Context())
	require.NoError(t, err)
	for _, delivery := range stored {
		assert.Empty(t, delivery.Lease)
		counts[fmt.Sprintf("%s %d", delivery.Status, delivery.Attempts)]++
	}
	assert.Equal(t, map[string]int{"success 1": 1, "pending 1": 1, "pending 0": 3}, counts)
	assert.Equal(t, int64(1), app.webhook(t, hook.ID).Failures)

	// A change of the webhook ends a batch, too.
	hook = app.webhook(t, hook.ID)
	deliveries, err = claim(t.Context(), app.client, hook.ID, 5, time.Minute)
	require.NoError(t, err)
	require.Len(t, deliveries, 3)
	s.results = newResultWriter(t.Context(), ws)
	ws.changed(t.Context())
	s.begin(hook.ID)
	s.send(hook, deliveries, 0)
	s.results.close()
	assert.Equal(t, 2, requests, "not even the first one")
}

func pendingNotes(t *testing.T, app *testApp, count int) {
	t.Helper()
	for range count {
		_, err := db.Builder[*entity.Entity](app.client, "note").Create(t.Context(), entity.New().Set("title", "one"))
		require.NoError(t, err)
	}
}

// On SQLite, a bulk change becomes much slower if the sender waits for the lock, too.
func TestSenderGivesWayToBulkChanges(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer server.Close()
	ws, app := newTestService(t, fs.WebhookConfig{})
	app.createWebhook(t, server.URL)
	ws.Refresh(t.Context())
	pendingNotes(t, app, 3)

	small := ws.Begin(&db.RecordedMutation{Originals: make([]*entity.Entity, bulkRecords-1)})
	defer small()
	first := ws.Begin(&db.RecordedMutation{Originals: make([]*entity.Entity, bulkRecords)})
	second := ws.Begin(&db.RecordedMutation{Originals: make([]*entity.Entity, bulkRecords)})
	ws.Start()
	defer ws.Stop(t.Context())
	first()
	time.Sleep(300 * time.Millisecond)
	assert.Zero(t, requests.Load())
	second()
	assert.Eventually(t, func() bool { return requests.Load() == 3 }, 5*time.Second, 10*time.Millisecond)
}

// The app must not wait for a bulk change to stop.
func TestSenderStopsDuringBulkChange(t *testing.T) {
	ws, app := newTestService(t, fs.WebhookConfig{})
	app.createWebhook(t, "https://a.example/")
	ws.Refresh(t.Context())
	pendingNotes(t, app, 1)
	defer ws.Begin(&db.RecordedMutation{Originals: make([]*entity.Entity, bulkRecords)})()
	ws.Start()
	time.Sleep(100 * time.Millisecond)
	started := time.Now()
	ws.Stop(t.Context())
	assert.Less(t, time.Since(started), 5*time.Second)
	stored, err := db.Builder[*fs.WebhookDelivery](app.client).Get(t.Context())
	require.NoError(t, err)
	require.Len(t, stored, 1)
	assert.Zero(t, stored[0].Attempts)
}

func TestPacerPauses(t *testing.T) {
	p := &pacer{}
	p.run(t.Context(), func() { time.Sleep(50 * time.Millisecond) })
	started := time.Now()
	p.run(t.Context(), func() {})
	assert.GreaterOrEqual(t, time.Since(started), 150*time.Millisecond)

	p.run(t.Context(), func() { time.Sleep(50 * time.Millisecond) })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	started = time.Now()
	p.run(ctx, func() {})
	assert.Less(t, time.Since(started), 150*time.Millisecond)
}

package fastschema_test

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/utils"
	webhookservice "github.com/fastschema/fastschema/services/webhook"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A bulk change has one event per record.
func TestWebhookBulkChanges(t *testing.T) {
	a := newWebhookApp(t)
	a.createWebhook("article")
	articles := utils.Must(a.DB().Model("article"))
	const count = 1100 // more than one batch
	require.NoError(t, db.WithTx(a.DB(), t.Context(), func(tx db.Client) error {
		articles := utils.Must(tx.Model("article"))
		for i := range count {
			if _, err := articles.Create(t.Context(), entity.New().Set("title", fmt.Sprint(i))); err != nil {
				return err
			}
		}
		return nil
	}))
	affected, err := articles.Mutation().Where(db.NEQ("title", "7")).Update(t.Context(), entity.New().Set("body", "new"))
	require.NoError(t, err)
	assert.Equal(t, count-1, affected)
	_, err = articles.Mutation().Delete(t.Context())
	require.NoError(t, err)

	records := map[string]map[string]bool{}
	for _, delivery := range a.deliveries() {
		if records[delivery.Event] == nil {
			records[delivery.Event] = map[string]bool{}
		}
		records[delivery.Event][delivery.RecordID] = true
		if delivery.Event == "content.update" {
			require.Contains(t, delivery.Payload, `"changed":["body"]`)
		}
	}
	assert.Len(t, records["content.create"], count)
	assert.Len(t, records["content.update"], count-1)
	assert.Len(t, records["content.delete"], count)
}

func TestWebhookLargeRecord(t *testing.T) {
	a := newWebhookApp(t)
	a.createWebhook("article")
	a.ok("POST", "/api/content/article", map[string]any{"title": "large", "body": strings.Repeat("x", 300<<10)})
	delivery := a.deliveries()[0]
	assert.Less(t, len(delivery.Payload), 1000)
	assert.Contains(t, delivery.Payload, `"data":{"id":"`+delivery.RecordID+`"},"truncated":true`)
}

// Two instances share the database: every delivery is sent once.
func TestWebhookTwoInstances(t *testing.T) {
	a := newWebhookApp(t)
	a.createWebhook("article")
	const count = 60
	for i := range count {
		_, err := db.Builder[*entity.Entity](a.DB(), "article").Create(t.Context(), entity.New().Set("title", fmt.Sprint(i)))
		require.NoError(t, err)
	}
	a.target.setAnswer(func(http.ResponseWriter, *http.Request) { time.Sleep(5 * time.Millisecond) })
	other := webhookservice.New(a)
	other.Configure(a.Config().WebhookConfig, a.OutboundClient())
	other.Start()
	defer other.Stop(t.Context())
	a.start()
	a.target.wait(t, count)
	time.Sleep(200 * time.Millisecond)
	ids := map[string]bool{}
	for _, request := range a.target.all() {
		ids[request.header.Get("webhook-id")] = true
	}
	assert.Len(t, ids, count)
	assert.Len(t, a.target.all(), count, "nothing is sent twice")
}

// A receiver that does not answer must not stop the others, and has few requests.
func TestWebhookSlowReceiver(t *testing.T) {
	a := newWebhookApp(t, func(config *fs.Config) { config.ShutdownTimeout = 1 }).start()
	slow, release := newReceiver(t), make(chan struct{})
	var running, most atomic.Int32
	slow.setAnswer(func(http.ResponseWriter, *http.Request) {
		if now := running.Add(1); now > most.Load() {
			most.Store(now)
		}
		<-release
		running.Add(-1)
	})
	a.ok("POST", "/api/webhook", map[string]any{
		"name": "slow", "url": slow.URL, "schemas": []string{"article"}, "events": allEvents,
	})
	a.createWebhook("article")
	for i := range 20 {
		a.createArticle(fmt.Sprint(i))
	}
	a.target.wait(t, 20)
	assert.Equal(t, int32(4), most.Load())
	close(release)
	slow.wait(t, 20)
}

// An instance that was too slow does not overwrite the state of the one that has the
// delivery now.
func TestWebhookLateResult(t *testing.T) {
	a := newWebhookApp(t).start()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	a.target.setAnswer(func(http.ResponseWriter, *http.Request) {
		entered <- struct{}{}
		<-release
	})
	a.createWebhook("article")
	a.createArticle("one")
	<-entered
	_, err := a.DB().Exec(t.Context(), "UPDATE _webhook_deliveries SET lease = 'other', attempts = 2")
	require.NoError(t, err)
	close(release)

	ctx, err := contextFor(5 * time.Second)
	require.NoError(t, err)
	a.Services().Webhook().Stop(ctx)
	delivery := a.deliveries()[0]
	assert.Equal(t, "pending", delivery.Status)
	assert.Equal(t, "other", delivery.Lease)
	assert.Equal(t, int64(2), delivery.Attempts)
}

// A shutdown waits for running requests and gives the others back at once.
func TestWebhookShutdown(t *testing.T) {
	for name, delay := range map[string]time.Duration{"answer": 300 * time.Millisecond, "timeout": 5 * time.Second} {
		t.Run(name, func(t *testing.T) {
			var client db.Client
			a := newWebhookApp(t, func(config *fs.Config) { config.ShutdownTimeout = 1 }).start()
			a.createWebhook("article")
			entered, release := make(chan struct{}, 1), make(chan struct{})
			a.target.setAnswer(func(_ http.ResponseWriter, req *http.Request) {
				entered <- struct{}{}
				select {
				case <-time.After(delay):
				case <-release:
				}
			})
			defer close(release)
			a.createArticle("one")
			<-entered

			service := a.Services().Webhook()
			started := time.Now()
			ctx, err := contextFor(time.Second)
			require.NoError(t, err)
			service.StopClaiming()
			a.createArticle("two")
			service.Stop(ctx)
			assert.Less(t, time.Since(started), 3*time.Second)

			client = a.DB()
			deliveries, err := db.Builder[*fs.WebhookDelivery](client).Order("id").Get(t.Context())
			require.NoError(t, err)
			require.Len(t, deliveries, 2)
			assert.Equal(t, "pending", deliveries[1].Status, "the sender has stopped")
			assert.Equal(t, int64(0), deliveries[1].Attempts)
			if name == "answer" {
				assert.Equal(t, "success", deliveries[0].Status)
				return
			}
			assert.Equal(t, "pending", deliveries[0].Status)
			assert.Equal(t, int64(0), deliveries[0].Attempts, "the receiver is not to blame")
			assert.Empty(t, deliveries[0].Lease)
			assert.LessOrEqual(t, deliveries[0].NextAttemptAt, time.Now().UnixMilli())
		})
	}
}

// The app itself gives the deliveries back whose receiver does not answer.
func TestWebhookAppShutdown(t *testing.T) {
	var database string
	a := newWebhookApp(t, func(config *fs.Config) {
		config.ShutdownTimeout, database = 1, filepath.Join(config.Dir, "test.db")
		config.DBConfig = &db.Config{Driver: "sqlite", Name: database}
	}).start()
	a.createWebhook("article")
	entered, release := make(chan struct{}, 1), make(chan struct{})
	a.target.setAnswer(func(http.ResponseWriter, *http.Request) {
		entered <- struct{}{}
		<-release
	})
	defer close(release)
	a.createArticle("one")
	<-entered
	started := time.Now()
	require.NoError(t, a.Shutdown())
	assert.Less(t, time.Since(started), 4*time.Second)

	client := utils.Must(entdbadapter.NewEntClient(
		&db.Config{Driver: "sqlite", Name: database, MigrationMode: "manual", Logger: a.log}, a.SchemaBuilder(),
	))
	defer func() { require.NoError(t, client.Close()) }()
	rows, err := client.Query(t.Context(), "SELECT status, attempts, lease FROM _webhook_deliveries")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "pending", rows[0].Get("status"))
	assert.EqualValues(t, 0, rows[0].Get("attempts"))
	assert.Empty(t, rows[0].Get("lease"))
}

// A test does not count for the webhook, neither as a failure nor as a success.
func TestWebhookTestEventDoesNotCount(t *testing.T) {
	a := newWebhookApp(t)
	id, _ := a.createWebhook("article")
	failures := func() any { return a.ok("GET", "/api/webhook", nil).get("items", 0, "failures") }
	for _, status := range []int{500, 410} {
		a.target.setAnswer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
		assert.Equal(t, "failed", a.ok("POST", "/api/webhook/"+id+"/test", nil).text("status"))
	}
	assert.Equal(t, 0.0, failures())
	assert.Equal(t, true, a.ok("GET", "/api/webhook", nil).get("items", 0, "active"))

	_, err := a.DB().Exec(t.Context(), "UPDATE _webhooks SET failures = 7")
	require.NoError(t, err)
	a.target.setAnswer(nil)
	assert.Equal(t, "success", a.ok("POST", "/api/webhook/"+id+"/test", nil).text("status"))
	assert.Equal(t, 7.0, failures())
}

// A change of the schemas replaces the client of the database.
func TestWebhookAfterReload(t *testing.T) {
	a := newWebhookApp(t).start()
	a.createWebhook("*")
	before := a.DB()
	other := strings.ReplaceAll(articleSchema, "article", "other")
	a.ok("POST", "/api/schema", utils.Must(utils.ParseHJSON[map[string]any]([]byte(other))))
	assert.NotSame(t, before, a.DB())
	a.ok("POST", "/api/content/other", map[string]any{"title": "after reload"})
	assert.Equal(t, "other", a.target.wait(t, 1)[0].data["schema"])
}

// The lease of an instance that has ended runs out.
func TestWebhookAbandonedDelivery(t *testing.T) {
	a := newWebhookApp(t, func(config *fs.Config) { config.WebhookConfig.MaxAttempts = 3 })
	a.createWebhook("article")
	for range 3 {
		a.createArticle("x")
	}
	ids := utils.Map(a.deliveries(), func(d *fs.WebhookDelivery) string { return d.ID.String() })
	set := func(id string, attempts int, next time.Time) {
		_, err := a.DB().Exec(t.Context(),
			"UPDATE _webhook_deliveries SET lease = 'other', attempts = ?, next_attempt_at = ? WHERE id = ?",
			attempts, next.UnixMilli(), id)
		require.NoError(t, err)
	}
	set(ids[0], 1, time.Now().Add(-time.Second))
	set(ids[1], 3, time.Now().Add(-time.Second))
	set(ids[2], 1, time.Now().Add(time.Hour))
	a.start()
	assert.Equal(t, 2.0, a.waitStatus(ids[0], "success").get("attempts"))
	failed := a.waitStatus(ids[1], "failed")
	assert.Equal(t, 3.0, failed.get("attempts"))
	assert.Contains(t, failed.text("error"), "not known")
	assert.Len(t, a.target.all(), 1, "the third one is being sent by another instance")
	assert.Equal(t, 422, a.send("POST", "/api/webhook/delivery/"+ids[2]+"/resend", a.root, nil).status)
}

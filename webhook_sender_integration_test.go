package fastschema_test

import (
	"context"
	"fmt"
	"io"
	"net"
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
	"github.com/fastschema/fastschema/schema"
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

// A bulk change must not fill the database with copies of large records. No event is
// lost, and the next change has its data again.
func TestWebhookBulkChangeOfLargeRecords(t *testing.T) {
	const count, limit = 60, 8 << 20
	a := newWebhookApp(t)
	articles := utils.Must(a.DB().Model("article"))
	for i := range count {
		_, err := articles.Create(t.Context(), entity.New().Set("title", fmt.Sprint(i)).Set("body", strings.Repeat("x", 200<<10)))
		require.NoError(t, err)
	}
	a.createWebhook("article")
	a.createWebhook("*")
	for range 2 {
		_, err := a.DB().Exec(t.Context(), "DELETE FROM _webhook_deliveries")
		require.NoError(t, err)
		_, err = articles.Mutation().Update(t.Context(), entity.New().Set("title", "changed"))
		require.NoError(t, err)

		size, full, records := 0, 0, map[string]int{}
		for _, delivery := range a.deliveries() {
			records[delivery.RecordID]++
			size += len(delivery.Payload)
			assert.Contains(t, delivery.Payload, `"changed":[`)
			if strings.Contains(delivery.Payload, `"truncated":true`) {
				assert.Contains(t, delivery.Payload, `"data":{"id":"`+delivery.RecordID+`"}`)
			} else {
				full++
				assert.Contains(t, delivery.Payload, `"title":"changed"`)
			}
		}
		require.Len(t, records, count)
		for _, n := range records {
			assert.Equal(t, 2, n)
		}
		assert.LessOrEqual(t, size, limit+2*count*1000)
		assert.Equal(t, limit/(201<<10), full)
	}
}

// SQLite has one writer at a time, so the sender must not have a transaction for every
// message.
func TestWebhookSenderWritesTogether(t *testing.T) {
	const count = 600
	a := newWebhookApp(t, func(config *fs.Config) {
		config.DBConfig = &db.Config{Driver: "sqlite", Name: config.Dir + "/test.db", LogQueries: true, Logger: config.Logger}
	})
	a.createWebhook("article")
	require.NoError(t, db.WithTx(a.DB(), t.Context(), func(tx db.Client) error {
		for i := range count {
			if _, err := db.Builder[*entity.Entity](tx, "article").Create(t.Context(), entity.New().Set("title", fmt.Sprint(i))); err != nil {
				return err
			}
		}
		return nil
	}))
	before := len(a.log.All())
	a.start()
	a.target.wait(t, count)
	require.Eventually(t, func() bool {
		n, err := db.Builder[*fs.WebhookDelivery](a.DB()).Where(db.EQ("status", "success")).Count(t.Context())
		return err == nil && n == count
	}, patience, 50*time.Millisecond)
	ctx, err := contextFor(patience)
	require.NoError(t, err)
	a.Services().Webhook().Stop(ctx)

	writes := 0
	for _, message := range a.log.All()[before:] {
		text := message.String()
		if strings.Contains(text, "committed") || strings.Contains(text, "driver.Exec: query=UPDATE `_webhook_deliveries`") {
			writes++
		}
	}
	t.Logf("%d writes for %d messages", writes, count)
	assert.NotZero(t, writes)
	assert.Less(t, writes, count/5)
	assert.Len(t, a.target.all(), count)
	for _, delivery := range a.deliveries() {
		assert.Equal(t, int64(1), delivery.Attempts)
	}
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
		now := running.Add(1)
		for old := most.Load(); now > old && !most.CompareAndSwap(old, now); old = most.Load() {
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
	require.Eventually(t, func() bool { return running.Load() == 4 }, patience, time.Millisecond)
	close(release)
	slow.wait(t, 20)
	assert.Equal(t, int32(4), most.Load())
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

	ctx, err := contextFor(patience)
	require.NoError(t, err)
	a.Services().Webhook().Stop(ctx)
	delivery := a.deliveries()[0]
	assert.Equal(t, "pending", delivery.Status)
	assert.Equal(t, "other", delivery.Lease)
	assert.Equal(t, int64(2), delivery.Attempts)
}

// A shutdown waits for running requests and gives the others back at once.
func TestWebhookShutdown(t *testing.T) {
	for name, limit := range map[string]time.Duration{"answer": patience, "timeout": time.Second} {
		t.Run(name, func(t *testing.T) {
			var client db.Client
			a := newWebhookApp(t, func(config *fs.Config) {
				config.ShutdownTimeout, config.WebhookConfig.Timeout = 1, 300
			}).start()
			a.createWebhook("article")
			entered, release := make(chan struct{}, 1), make(chan struct{})
			a.target.setAnswer(func(_ http.ResponseWriter, req *http.Request) {
				entered <- struct{}{}
				if name == "answer" {
					time.Sleep(300 * time.Millisecond)
					return
				}
				<-release
			})
			defer close(release)
			a.createArticle("one")
			<-entered

			service := a.Services().Webhook()
			ctx, err := contextFor(limit)
			require.NoError(t, err)
			service.StopClaiming()
			a.createArticle("two")
			// The receiver only answers after the test, so a Stop that waits for it does not
			// return in time.
			returnsInTime(t, func() { service.Stop(ctx) })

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
		config.ShutdownTimeout, config.WebhookConfig.Timeout = 1, 300
		database = filepath.Join(config.Dir, "test.db")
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
	returnsInTime(t, func() { assert.NoError(t, a.Shutdown()) })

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

// A hook can take long, as the audit log does. Messages must not be stored meanwhile for
// a webhook that everybody already sees as turned off.
func TestWebhookTurnedOffBeforeHooksEnd(t *testing.T) {
	a := newWebhookApp(t)
	a.createWebhook("article")
	a.OnPostDBUpdate(func(
		_ context.Context, s *schema.Schema, _ *[]*db.Predicate, _ *entity.Entity, _ []*entity.Entity, _ int,
	) error {
		if s.Name == "_webhook" {
			time.Sleep(500 * time.Millisecond)
		}
		return nil
	})
	a.start()
	a.target.setAnswer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGone) })
	a.createArticle("one")
	require.Eventually(t, func() bool {
		return a.ok("GET", "/api/webhook", nil).get("items", 0, "active") == false
	}, patience, 5*time.Millisecond)
	a.createArticle("two")
	assert.Len(t, a.deliveries(), 1)
}

// Requests that are running can still change content during a shutdown. Their messages
// are for the next start, because nobody would wait for the answers.
func TestWebhookNoNewMessagesDuringShutdown(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	_, port, _ := net.SplitHostPort(address)
	a := newWebhookApp(t, func(config *fs.Config) { config.Port, config.ShutdownTimeout = port, 300 })
	a.createWebhook("article")
	accepts := func() bool {
		conn, err := net.Dial("tcp", address)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}
	entered := make(chan struct{})
	a.AddResource(fs.Get("late", func(c fs.Context, _ any) (string, error) {
		close(entered)
		for accepts() {
			time.Sleep(10 * time.Millisecond)
		}
		_, err := db.Builder[*entity.Entity](a.DB(), "article").Create(c, entity.New().Set("title", "late"))
		time.Sleep(500 * time.Millisecond) // the sender would need much less
		return "stored", err
	}, &fs.Meta{Public: true}))
	stopped := make(chan error, 1)
	go func() { stopped <- a.Start() }()
	require.Eventually(t, accepts, patience, 10*time.Millisecond)

	answer := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + address + "/late")
		if err != nil {
			answer <- err.Error()
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		answer <- string(body)
	}()
	<-entered
	returnsInTime(t, func() { assert.NoError(t, a.Shutdown()) })
	assert.Contains(t, <-answer, "stored")
	assert.NoError(t, <-stopped)
	assert.Empty(t, a.target.all())
}

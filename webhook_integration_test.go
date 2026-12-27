package fastschema_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/webhook"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWebhookEvents(t *testing.T) {
	for name, softDeletes := range map[string]bool{"delete": false, "soft delete": true} {
		t.Run(name, func(t *testing.T) {
			a := newWebhookApp(t, func(config *fs.Config) {
				config.DBConfig = &db.Config{Driver: "sqlite", Name: config.Dir + "/test.db", UseSoftDeletes: softDeletes}
			}).start()
			webhookID, secret := a.createWebhook("article")
			id := a.createArticle("first")
			a.ok("PUT", "/api/content/article/"+id, map[string]any{"title": "second", "hidden": "other-value"})
			a.ok("DELETE", "/api/content/article/"+id, nil)

			byType := map[string]received{}
			for _, request := range a.target.wait(t, 3) {
				kind, _ := request.data["type"].(string)
				byType[kind] = request
				assert.NotContains(t, request.body, "hidden")
				assert.Equal(t, "article", request.data["schema"])
				assert.Equal(t, request.data["id"], request.header.Get(webhook.HeaderID))
				created, err := time.Parse(time.RFC3339, request.data["created_at"].(string))
				require.NoError(t, err)
				assert.WithinDuration(t, time.Now(), created, time.Minute)
				verify(t, request, secret)
			}
			require.Len(t, byType, 3)
			data := func(kind string) map[string]any { return byType[kind].data["data"].(map[string]any) }
			assert.Equal(t, "first", data("content.create")["title"])
			assert.NotNil(t, data("content.create")["created_at"])
			assert.Equal(t, "second", data("content.update")["title"])
			assert.Equal(t, []any{"title"}, byType["content.update"].data["changed"])
			assert.Equal(t, "second", data("content.delete")["title"])
			assert.NotContains(t, byType["content.create"].data, "changed")
			for kind := range byType {
				assert.Equal(t, data("content.create")["id"], data(kind)["id"])
			}

			require.Eventually(t, func() bool {
				return a.ok("GET", "/api/webhook/delivery?status=success&webhook="+webhookID, nil).get("total") == 3.0
			}, patience, 20*time.Millisecond)
			a.ok("DELETE", "/api/webhook/"+webhookID, nil)
			assert.Empty(t, a.deliveries())
			rows, err := a.DB().Query(t.Context(), "SELECT id FROM _webhooks")
			require.NoError(t, err)
			assert.Empty(t, rows, "the secret must be gone")
		})
	}
}

// verify checks a request like a library for Standard Webhooks.
func verify(t *testing.T, request received, secret string) {
	t.Helper()
	timestamp, err := time.ParseDuration(request.header.Get(webhook.HeaderTimestamp) + "s")
	require.NoError(t, err)
	signature, err := webhook.Sign(secret, request.header.Get(webhook.HeaderID), time.Unix(0, 0).Add(timestamp), []byte(request.body))
	require.NoError(t, err)
	assert.Contains(t, strings.Split(request.header.Get(webhook.HeaderSignature), " "), signature)
}

func TestWebhookTransactions(t *testing.T) {
	a := newWebhookApp(t)
	a.createWebhook("article")
	ctx := context.Background()
	create := func(client db.Client, title string) error {
		_, err := db.Builder[*entity.Entity](client, "article").Create(ctx, entity.New().Set("title", title))
		return err
	}
	errRollback := errors.New("rollback")
	require.ErrorIs(t, db.WithTx(a.DB(), ctx, func(tx db.Client) error {
		require.NoError(t, create(tx, "rolled back"))
		return errRollback
	}), errRollback)
	assert.Empty(t, a.deliveries())

	require.NoError(t, db.WithTx(a.DB(), ctx, func(tx db.Client) error { return create(tx, "committed") }))
	require.Len(t, a.deliveries(), 1)

	// Without the table of the deliveries, a change must fail instead of losing its event.
	_, err := a.DB().Exec(ctx, "ALTER TABLE _webhook_deliveries RENAME TO moved")
	require.NoError(t, err)
	require.ErrorContains(t, create(a.DB(), "lost"), "webhook events cannot be stored")
	assert.NotContains(t, a.ok("GET", "/api/content/article", nil).body, "lost")
	_, err = a.DB().Exec(ctx, "ALTER TABLE moved RENAME TO _webhook_deliveries")
	require.NoError(t, err)

	// The delivery was stored before the start.
	assert.Empty(t, a.target.all())
	a.start()
	assert.Contains(t, a.target.wait(t, 1)[0].body, "committed")
}

func TestWebhookRetry(t *testing.T) {
	a := newWebhookApp(t, func(config *fs.Config) { config.WebhookConfig.MaxAttempts = 2 }).start()
	webhookID, _ := a.createWebhook("article")
	a.target.setAnswer(func(w http.ResponseWriter, _ *http.Request) {
		http.Redirect(w, &http.Request{}, a.target.URL+"/other", http.StatusFound)
	})
	a.createArticle("one")
	a.target.wait(t, 1)
	var delivery *fs.WebhookDelivery
	require.Eventually(t, func() bool {
		delivery = a.deliveries()[0]
		return delivery.Error != ""
	}, patience, 10*time.Millisecond)
	assert.Equal(t, "pending", delivery.Status)
	assert.Equal(t, int64(1), delivery.Attempts)
	assert.Contains(t, delivery.Error, "status 302, redirects are not followed")
	assert.GreaterOrEqual(t, delivery.NextAttemptAt-delivery.LastAttemptAt, int64(8000))
	assert.LessOrEqual(t, time.Until(time.UnixMilli(delivery.NextAttemptAt)), 12*time.Second)

	// The last attempt.
	id := delivery.ID.String()
	a.target.setAnswer(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("<b>no\x00\x1b</b>" + strings.Repeat("x", 5000)))
	})
	_, err := a.DB().Exec(t.Context(), "UPDATE _webhook_deliveries SET next_attempt_at = 1")
	require.NoError(t, err)
	failed := a.waitStatus(id, "failed")
	assert.Equal(t, 500.0, failed.get("response_status"))
	assert.Equal(t, 2.0, failed.get("attempts"))
	assert.True(t, strings.HasPrefix(failed.text("response_body"), "<b>no</b>xxx"))
	assert.LessOrEqual(t, len(failed.text("response_body")), 1024)
	require.Eventually(t, func() bool {
		return a.ok("GET", "/api/webhook", nil).get("items", 0, "failures") == 2.0
	}, patience, 10*time.Millisecond)

	// Send it again, with the same ID and body.
	a.target.setAnswer(nil)
	a.ok("POST", "/api/webhook/delivery/"+id+"/resend", nil)
	assert.Equal(t, 1.0, a.waitStatus(id, "success").get("attempts"))
	requests := a.target.all()
	require.Len(t, requests, 3)
	assert.Equal(t, requests[0].body, requests[2].body)
	require.Eventually(t, func() bool {
		return a.ok("GET", "/api/webhook", nil).get("items", 0, "failures") == 0.0
	}, patience, 10*time.Millisecond)

	// The receiver does not want messages anymore.
	a.target.setAnswer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGone) })
	a.createArticle("two")
	require.Eventually(t, func() bool {
		return a.ok("GET", "/api/webhook", nil).get("items", 0, "active") == false
	}, patience, 10*time.Millisecond)
	assert.Contains(t, a.ok("GET", "/api/webhook", nil).text("items", 0, "disabled_reason"), "410")
	a.createArticle("three")
	assert.Len(t, a.deliveries(), 2, "a webhook that is turned off gets no events")
	assert.Equal(t, 400, a.send("POST", "/api/webhook/delivery/"+id+"/resend", a.root, nil).status)

	// A test works anyway, and turning it on again forgets the reason.
	a.target.setAnswer(nil)
	assert.Equal(t, "success", a.ok("POST", "/api/webhook/"+webhookID+"/test", nil).text("status"))
	assert.Equal(t, "webhook.test", a.target.all()[4].data["type"])
	assert.Empty(t, a.ok("PUT", "/api/webhook/"+webhookID, map[string]any{"active": true}).text("disabled_reason"))
}

// Messages from before a webhook was turned on do not count for the limit of waiting ones.
func TestWebhookActivatedAt(t *testing.T) {
	a := newWebhookApp(t)
	activated := func() int64 {
		webhooks, err := db.Builder[*fs.Webhook](a.DB()).Get(t.Context())
		require.NoError(t, err)
		require.Len(t, webhooks, 1)
		return webhooks[0].ActivatedAt
	}
	started := time.Now().UnixMilli()
	id, _ := a.createWebhook("article")
	assert.GreaterOrEqual(t, activated(), started)

	_, err := a.DB().Exec(t.Context(), "UPDATE _webhooks SET activated_at = 1")
	require.NoError(t, err)
	for _, change := range []map[string]any{{"active": true}, {"name": "new"}, {"active": false}} {
		a.ok("PUT", "/api/webhook/"+id, change)
		assert.Equal(t, int64(1), activated(), "%v", change)
	}
	a.ok("PUT", "/api/webhook/"+id, map[string]any{"active": true})
	assert.GreaterOrEqual(t, activated(), started)
}

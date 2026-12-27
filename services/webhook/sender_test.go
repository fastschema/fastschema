package webhookservice

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/pkg/webhook"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// patience is the limit for what must happen. It is only reached if a test fails.
const patience = 30 * time.Second

// countRequests starts a receiver that accepts everything.
func countRequests(t *testing.T) (url string, count *atomic.Int64) {
	t.Helper()
	count = &atomic.Int64{}
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { count.Add(1) }))
	t.Cleanup(server.Close)
	return server.URL, count
}

func beginBulkChange(ws *WebhookService) (end func()) {
	return ws.Begin(&db.RecordedMutation{Originals: make([]*entity.Entity, bulkRecords)})
}

// The wait for a bulk change can be long. A webhook that is changed meanwhile must not get
// messages as it was before.
func TestWebhookChangedDuringBulkChange(t *testing.T) {
	const count = 8
	for name, test := range map[string]struct {
		change func(newURL string) *entity.Entity
		here   bool // or by another instance
	}{
		"turned off":              {func(string) *entity.Entity { return entity.New().Set("active", false) }, true},
		"turned off by another":   {func(string) *entity.Entity { return entity.New().Set("active", false) }, false},
		"another URL":             {func(url string) *entity.Entity { return entity.New().Set("url", url) }, true},
		"another URL, by another": {func(url string) *entity.Entity { return entity.New().Set("url", url) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			oldURL, atOld := countRequests(t)
			newURL, atNew := countRequests(t)
			controlURL, atControl := countRequests(t)
			ws, app := newTestService(t, fs.WebhookConfig{})
			hook := app.createWebhook(t, oldURL)
			app.createWebhook(t, controlURL)
			ws.Refresh(t.Context())
			pendingNotes(t, app, count)

			end := beginBulkChange(ws)
			ws.Start()
			defer ws.Stop(t.Context())
			time.Sleep(300 * time.Millisecond) // the sender has found the webhooks
			change := test.change(newURL)
			_, err := db.Update[*fs.Webhook](t.Context(), app.client, change, []*db.Predicate{db.EQ("id", hook.ID)})
			require.NoError(t, err)
			if test.here {
				ws.changed(t.Context())
			}
			end()

			expected := int64(count)
			if change.Get("active") == false {
				expected = 0
			}
			assert.Eventually(t, func() bool {
				return atControl.Load() == count && atNew.Load() == expected
			}, patience, 10*time.Millisecond)
			assert.Zero(t, atOld.Load())
		})
	}
}

// A message is signed with the secret of now, not with that from before the wait.
func TestSecretChangedDuringBulkChange(t *testing.T) {
	signed := make(chan bool, 1)
	secret := utils.Must(webhook.NewSecret())
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		seconds, _ := strconv.ParseInt(req.Header.Get(webhook.HeaderTimestamp), 10, 64)
		signature, _ := webhook.Sign(secret, req.Header.Get(webhook.HeaderID), time.Unix(seconds, 0), body)
		signed <- signature == req.Header.Get(webhook.HeaderSignature)
	}))
	defer server.Close()
	ws, app := newTestService(t, fs.WebhookConfig{})
	app.createWebhook(t, server.URL)
	ws.Refresh(t.Context())
	pendingNotes(t, app, 1)

	end := beginBulkChange(ws)
	ws.Start()
	defer ws.Stop(t.Context())
	time.Sleep(300 * time.Millisecond)
	encrypted := utils.Must(utils.Encrypt(secret, app.key))
	_, err := db.Update[*fs.Webhook](t.Context(), app.client, entity.New().Set("secret", encrypted), nil)
	require.NoError(t, err)
	ws.changed(t.Context())
	end()
	select {
	case valid := <-signed:
		assert.True(t, valid)
	case <-time.After(patience):
		t.Fatal("no request")
	}
}

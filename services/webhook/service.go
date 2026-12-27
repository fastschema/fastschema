// Package webhookservice tells other servers about changes of the content. A message is
// stored in the transaction of the change and sent after that, so a message is neither
// lost by a restart nor sent for a change that is rolled back.
package webhookservice

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/outbound"
	"github.com/google/uuid"
)

// allSchemas in the list of a webhook stands for every schema that can have events.
const allSchemas = "*"

// queryTimeout limits the queries that no request waits for.
const queryTimeout = 10 * time.Second

type AppLike interface {
	DB() db.Client
	Logger() logger.Logger
	Key() string
}

type WebhookService struct {
	app    AppLike
	config *fs.WebhookConfig
	client *outbound.Client

	refreshMu    sync.Mutex // held while the subscriptions are loaded
	refreshError string     // the last one, to report it once
	active       atomic.Pointer[[]subscription]
	changes      atomic.Int64 // counts the changes of webhooks by this instance

	maxPending int
	pace       *pacer // of the sender

	senderMu sync.Mutex // protects sender
	sender   *sender
	tests    chan struct{} // limits the test events that are sent at the same time
}

// subscription is what the recorder needs to know about an active webhook.
type subscription struct {
	id      uuid.UUID
	schemas []string
	events  []string
}

func (s *subscription) wants(schemaName, event string) bool {
	return slices.Contains(s.events, event) &&
		(slices.Contains(s.schemas, allSchemas) || slices.Contains(s.schemas, schemaName))
}

func New(app AppLike) *WebhookService {
	return &WebhookService{
		app: app, tests: make(chan struct{}, maxTests), maxPending: defaultMaxPending, pace: newPacer(),
	}
}

// Configure turns the webhooks on, if the config says so.
func (ws *WebhookService) Configure(config *fs.WebhookConfig, client *outbound.Client) {
	ws.config, ws.client = config, client
}

// Refresh loads the active webhooks. The current ones stay if that fails, for example
// because the migrations are not applied yet.
func (ws *WebhookService) Refresh(ctx context.Context) {
	if !ws.config.IsEnabled() {
		return
	}

	// A refresh that read older webhooks must not finish last.
	ws.refreshMu.Lock()
	defer ws.refreshMu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	webhooks, err := db.Builder[*fs.Webhook](ws.app.DB()).
		Where(db.IsTrue("active")).
		Select("id", "schemas", "events").
		Get(ctx)
	if err != nil {
		if ctx.Err() == nil && err.Error() != ws.refreshError {
			ws.refreshError = err.Error()
			ws.app.Logger().Warn(fmt.Sprintf("webhook: the webhooks cannot be loaded, changes of them have no effect: %v", err))
		}
		return
	}

	ws.refreshError = ""
	subscriptions := make([]subscription, 0, len(webhooks))
	for _, webhook := range webhooks {
		subscriptions = append(subscriptions, subscription{webhook.ID, webhook.Schemas, webhook.Events})
	}
	ws.active.Store(&subscriptions)
}

// changed applies the change of a webhook. The sender must not use the old one anymore.
func (ws *WebhookService) changed(ctx context.Context) {
	ws.changes.Add(1)
	ws.Refresh(ctx)
}

// subscribers returns the active webhooks that want the event.
func (ws *WebhookService) subscribers(schemaName, event string) (ids []uuid.UUID) {
	subscriptions := ws.active.Load()
	if subscriptions == nil {
		return nil
	}

	for i := range *subscriptions {
		if (*subscriptions)[i].wants(schemaName, event) {
			ids = append(ids, (*subscriptions)[i].id)
		}
	}

	return ids
}

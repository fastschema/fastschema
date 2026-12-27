package webhookservice

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/google/uuid"
)

const (
	// pollInterval is how long a retry, or a message of another instance that has
	// stopped, waits at most after its time.
	pollInterval = 5 * time.Second

	maxRequests = 32
	// A slow receiver must leave requests for the others, one that fails even more.
	maxRequestsPerWebhook = 4
	maxRequestsIfFailing  = 1
	failingAfter          = 3 // failed attempts in a row

	// leaseMargin is the time to store the result, and for clocks that differ.
	leaseMargin = time.Minute
)

// sender sends the deliveries in the background.
type sender struct {
	service *WebhookService

	wake     chan struct{}
	ctx      context.Context    // ends when no more requests may begin
	stop     context.CancelFunc // of the loop
	stopped  chan struct{}
	abort    context.CancelFunc // of the requests
	abortCtx context.Context
	requests sync.WaitGroup
	results  *resultWriter
	close    sync.Once // of the results

	mu      sync.Mutex
	running map[uuid.UUID]int
	sizes   map[uuid.UUID]int // of the next batch
	total   int

	served  map[uuid.UUID]uint64 // when a webhook had its last turn
	turn    uint64
	refresh time.Time
	backlog time.Time // when it was checked
	lastErr string
}

// Start sends the stored deliveries and those to come until Stop is called. It does
// nothing if the webhooks are off.
func (ws *WebhookService) Start() {
	ws.senderMu.Lock()
	defer ws.senderMu.Unlock()
	if !ws.config.IsEnabled() || ws.sender != nil {
		return
	}

	ws.Refresh(context.Background())
	ctx, stop := context.WithCancel(context.Background())
	abortCtx, abort := context.WithCancel(context.Background())
	ws.sender = &sender{
		service: ws, wake: make(chan struct{}, 1), ctx: ctx, stop: stop, stopped: make(chan struct{}),
		abort: abort, abortCtx: abortCtx, results: newResultWriter(ctx, ws), refresh: time.Now(),
		running: map[uuid.UUID]int{}, sizes: map[uuid.UUID]int{}, served: map[uuid.UUID]uint64{},
	}
	go ws.sender.run(ctx)
}

// StopClaiming ends the search for deliveries. Requests that are running go on.
func (ws *WebhookService) StopClaiming() {
	if s := ws.currentSender(); s != nil {
		s.stop()
		<-s.stopped
	}
}

// Stop waits for the running requests until the context ends. The other ones are
// canceled, and another start sends their deliveries again.
func (ws *WebhookService) Stop(ctx context.Context) {
	s := ws.currentSender()
	if s == nil {
		return
	}

	ws.StopClaiming()
	finished := make(chan struct{})
	go func() {
		s.requests.Wait()
		close(finished)
	}()

	select {
	case <-finished:
	case <-ctx.Done():
	}
	s.abort()
	<-finished
	s.close.Do(s.results.close)
}

func (ws *WebhookService) currentSender() *sender {
	ws.senderMu.Lock()
	defer ws.senderMu.Unlock()

	return ws.sender
}

// wake makes the sender look for deliveries now.
func (ws *WebhookService) wake() {
	if s := ws.currentSender(); s != nil {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

func (s *sender) run(ctx context.Context) {
	defer close(s.stopped)
	poll := time.NewTicker(pollInterval)
	defer poll.Stop()

	for ctx.Err() == nil {
		// Other instances can change the webhooks.
		if time.Since(s.refresh) >= pollInterval {
			s.service.Refresh(ctx)
			s.refresh = time.Now()
		}

		var backlogErr error
		if time.Since(s.backlog) >= backlogInterval {
			backlogErr = s.service.turnOffBacklogs(ctx)
			s.backlog = time.Now()
		}

		err := errors.Join(backlogErr, s.dispatch(ctx))
		switch {
		case err == nil:
			s.lastErr = ""
		case ctx.Err() == nil && err.Error() != s.lastErr:
			s.lastErr = err.Error()
			s.service.app.Logger().Errorf("webhook: the deliveries cannot be loaded: %v", err)
		}

		select {
		case <-ctx.Done():
		case <-s.wake:
		case <-poll.C:
		}
	}
}

// dispatch starts requests for the due deliveries, as many as the limits allow.
func (s *sender) dispatch(ctx context.Context) error {
	if s.free() == 0 {
		return nil // the end of a request wakes the loop
	}

	client, changes := s.service.app.DB(), s.service.changes.Load()
	webhooks, err := s.due(ctx, client)
	if err != nil {
		return err
	}

	// Those that have waited longest are first.
	slices.SortFunc(webhooks, func(a, b *fs.Webhook) int { return cmp.Compare(s.served[a.ID], s.served[b.ID]) })
	var errs []error
	for _, webhook := range webhooks {
		limit := s.limit(webhook)
		if limit <= 0 || ctx.Err() != nil {
			continue
		}

		deliveries, err := s.claim(ctx, client, webhook, limit*s.batchSize(webhook))
		if err != nil {
			errs = append(errs, err)
			continue
		}

		s.turn++
		s.served[webhook.ID] = s.turn
		if len(deliveries) == 0 {
			continue
		}
		for batch := range slices.Chunk(deliveries, (len(deliveries)+limit-1)/limit) {
			s.begin(webhook.ID)
			go s.send(webhook, batch, changes)
		}
	}

	return errors.Join(errs...)
}

func (s *sender) due(ctx context.Context, client db.Client) ([]*fs.Webhook, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	return dueWebhooks(ctx, client, time.Now())
}

// claim is not canceled by a shutdown, because deliveries that are claimed but not sent
// would have to wait for the end of the lease.
func (s *sender) claim(
	ctx context.Context, client db.Client, webhook *fs.Webhook, limit int,
) (deliveries []*fs.WebhookDelivery, err error) {
	s.service.pace.run(ctx, func() {
		if ctx.Err() != nil {
			return
		}

		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), queryTimeout)
		defer cancel()
		deliveries, err = claim(ctx, client, webhook.ID, limit, s.service.lease())
	})

	return deliveries, err
}

func (s *sender) free() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return maxRequests - s.total
}

// limit returns how many more requests a webhook can have now.
func (s *sender) limit(webhook *fs.Webhook) int {
	limit := maxRequestsPerWebhook
	if webhook.Failures >= failingAfter {
		limit = maxRequestsIfFailing
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return min(limit-s.running[webhook.ID], maxRequests-s.total)
}

func (s *sender) begin(webhook uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.requests.Add(1)
	s.running[webhook]++
	s.total++
}

func (s *sender) end(webhook uuid.UUID) {
	s.mu.Lock()
	s.running[webhook]--
	if s.running[webhook] == 0 {
		delete(s.running, webhook)
	}
	s.total--
	s.mu.Unlock()

	s.requests.Done()
	s.service.wake()
}

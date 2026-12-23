package realtimeservice

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeClient struct {
	fs.WSClient

	id     string
	write  func(message string) error
	closed atomic.Bool
}

func (c *fakeClient) ID() string { return c.id }

func (c *fakeClient) Write(message []byte, _ ...fs.WSMessageType) error {
	return c.write(string(message))
}

func (c *fakeClient) Close(...string) error {
	c.closed.Store(true)
	return nil
}

// fakeSerializer counts how often it creates a message.
type fakeSerializer struct {
	name  string
	count *atomic.Int64
}

func (s fakeSerializer) key() string { return s.name }

func (s fakeSerializer) Serialize(data any) ([]byte, error) {
	s.count.Add(1)
	return fmt.Append(nil, s.name, data), nil
}

func newTestService() *RealtimeService {
	log := logger.CreateMockLogger(true)
	return &RealtimeService{
		topics:   &fs.SyncMap[string, *WSClientSerializers]{},
		Logger:   func() logger.Logger { return log },
		outboxes: map[fs.WSClient]*outbox{},
	}
}

func TestBroadcastKeepsTheOrder(t *testing.T) {
	service, count := newTestService(), &atomic.Int64{}
	received := make(chan string, 200)
	client := &fakeClient{write: func(message string) error { received <- message; return nil }}
	service.AddClient(client, "topic", fakeSerializer{"event ", count})

	for i := range 200 {
		service.Broadcast([]string{"topic"}, i)
	}
	for i := range 200 {
		select {
		case message := <-received:
			require.Equal(t, fmt.Sprintf("event %d", i), message)
		case <-time.After(5 * time.Second):
			require.FailNow(t, "missing event", "%d", i)
		}
	}
}

func TestBroadcastCreatesSharedMessagesOnce(t *testing.T) {
	service, count := newTestService(), &atomic.Int64{}
	var received sync.WaitGroup
	for i := range 100 {
		received.Add(1)
		client := &fakeClient{write: func(string) error { received.Done(); return nil }}
		service.AddClient(client, "topic", fakeSerializer{fmt.Sprint("filter ", i%2), count})
	}

	service.Broadcast([]string{"topic"}, 1)
	received.Wait()
	assert.Equal(t, int64(2), count.Load(), "one message per filter")
}

// A client that does not read must neither use more and more memory nor keep the
// other clients waiting.
func TestBroadcastClosesSlowClients(t *testing.T) {
	service, count := newTestService(), &atomic.Int64{}
	unblock := make(chan struct{})
	slow := &fakeClient{id: "slow", write: func(string) error {
		<-unblock
		return errors.New("closed")
	}}
	var fastCount atomic.Int64
	fast := &fakeClient{id: "fast", write: func(string) error { fastCount.Add(1); return nil }}
	service.AddClient(slow, "topic", fakeSerializer{"a", count})
	service.AddClient(fast, "topic", fakeSerializer{"b", count})

	goroutines := runtime.NumGoroutine()
	for i := range int64(2 * maxQueuedEvents) {
		service.Broadcast([]string{"topic"}, i)
		require.Eventually(t, func() bool { return fastCount.Load() == i+1 }, 5*time.Second, 10*time.Microsecond)
	}
	assert.Less(t, runtime.NumGoroutine(), goroutines+10)
	assert.Eventually(t, slow.closed.Load, 5*time.Second, time.Millisecond)
	assert.False(t, fast.closed.Load())
	close(unblock)

	clients, ok := service.Topics().Load("topic")
	require.True(t, ok)
	assert.Equal(t, []fs.WSClient{fast}, clients.Keys())
	assert.NoError(t, service.RemoveClient(fast))
	assert.Empty(t, service.outboxes)
	assert.Empty(t, service.Topics().Keys())
}

// A client that is added while the last other one is removed must stay.
func TestAddClientWhileRemovingClient(t *testing.T) {
	service, count := newTestService(), &atomic.Int64{}
	for range 2000 {
		first, second := &fakeClient{}, &fakeClient{}
		service.AddClient(first, "topic", fakeSerializer{"a", count})
		var done sync.WaitGroup
		done.Add(2)
		go func() { defer done.Done(); _ = service.RemoveClient(first) }()
		go func() { defer done.Done(); service.AddClient(second, "topic", fakeSerializer{"a", count}) }()
		done.Wait()

		clients, ok := service.Topics().Load("topic")
		require.True(t, ok)
		require.Equal(t, []fs.WSClient{second}, clients.Keys())
		require.NoError(t, service.RemoveClient(second))
	}
}

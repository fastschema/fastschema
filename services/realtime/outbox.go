package realtimeservice

import (
	"sync"

	"github.com/fastschema/fastschema/fs"
)

// maxQueuedEvents is the number of events that can wait for a client. A client
// that is so slow is disconnected, so that it does not use more and more memory.
const maxQueuedEvents = 256

// sharedSerializer is a serializer whose message is the same for all clients with
// an equal key.
type sharedSerializer interface {
	WSSerializer
	key() string
}

// broadcastEvent is one event for many clients.
type broadcastEvent struct {
	data any

	mu       sync.Mutex
	messages map[string]*sharedMessage
}

type sharedMessage struct {
	once sync.Once
	msg  []byte
	err  error
}

// message returns the message of the event for a serializer. Serializers with the
// same key create it only once.
func (e *broadcastEvent) message(serializer WSSerializer) ([]byte, error) {
	shared, ok := serializer.(sharedSerializer)
	if !ok {
		return serializer.Serialize(e.data)
	}

	key := shared.key()
	e.mu.Lock()
	message := e.messages[key]
	if message == nil {
		message = &sharedMessage{}
		if e.messages == nil {
			e.messages = map[string]*sharedMessage{}
		}
		e.messages[key] = message
	}
	e.mu.Unlock()

	message.once.Do(func() { message.msg, message.err = serializer.Serialize(e.data) })
	return message.msg, message.err
}

type queuedEvent struct {
	event      *broadcastEvent
	serializer WSSerializer
}

// outbox sends the events of one client one after another.
type outbox struct {
	client fs.WSClient
	topics map[string]struct{} // guarded by RealtimeService.mu

	mu      sync.Mutex
	queue   []queuedEvent
	sending bool
	closed  bool
}

// add queues an event. It returns false if the client is too slow.
func (o *outbox) add(event queuedEvent, send func(queuedEvent)) bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.closed {
		return true
	}

	if len(o.queue) >= maxQueuedEvents {
		o.closed, o.queue = true, nil
		return false
	}

	o.queue = append(o.queue, event)
	if !o.sending {
		o.sending = true
		go o.run(send)
	}

	return true
}

// run sends the queued events. It ends when there are no more.
func (o *outbox) run(send func(queuedEvent)) {
	for {
		o.mu.Lock()
		if len(o.queue) == 0 {
			o.sending, o.queue = false, nil
			o.mu.Unlock()
			return
		}
		event := o.queue[0]
		o.queue[0] = queuedEvent{}
		o.queue = o.queue[1:]
		o.mu.Unlock()

		send(event)
	}
}

func (o *outbox) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closed, o.queue = true, nil
}

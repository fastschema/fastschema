package realtimeservice

import (
	"sync"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
)

type AppLike interface {
	DB() db.Client
	Logger() logger.Logger
}

type WSSerializer interface {
	Serialize(data any) ([]byte, error)
}

type WSClientSerializers = fs.SyncMap[fs.WSClient, WSSerializer]

type RealtimeService struct {
	topics *fs.SyncMap[string, *WSClientSerializers]
	DB     func() db.Client
	Logger func() logger.Logger

	mu       sync.Mutex // guards changes of topics and outboxes
	outboxes map[fs.WSClient]*outbox
	deletes  pendingDeletes
}

func New(app AppLike) *RealtimeService {
	return &RealtimeService{
		topics:   &fs.SyncMap[string, *WSClientSerializers]{},
		DB:       app.DB,
		Logger:   app.Logger,
		outboxes: map[fs.WSClient]*outbox{},
	}
}

func (rs *RealtimeService) CreateResource(api *fs.Resource) {
	api.
		Group("realtime").
		Add(fs.NewResource("content", rs.Content, &fs.Meta{WS: "/content"}))
}

func (rs *RealtimeService) Topics() *fs.SyncMap[string, *WSClientSerializers] {
	return rs.topics
}

func (rs *RealtimeService) AddClient(client fs.WSClient, topic string, serializer WSSerializer) {
	rs.mu.Lock()
	defer rs.mu.Unlock()

	clientTopics, _ := rs.topics.LoadOrStore(topic, &WSClientSerializers{})
	clientTopics.Store(client, serializer)

	box := rs.outboxes[client]
	if box == nil {
		box = &outbox{client: client, topics: map[string]struct{}{}}
		rs.outboxes[client] = box
	}
	box.topics[topic] = struct{}{}
}

func (rs *RealtimeService) RemoveClient(client fs.WSClient, callCloses ...bool) error {
	rs.removeClient(client)

	if len(callCloses) > 0 && callCloses[0] {
		return client.Close()
	}

	return nil
}

func (rs *RealtimeService) removeClient(client fs.WSClient) {
	rs.mu.Lock()
	defer rs.mu.Unlock()

	box := rs.outboxes[client]
	if box == nil {
		return
	}

	delete(rs.outboxes, client)
	box.close()

	for topic := range box.topics {
		if clientSerializers, ok := rs.topics.Load(topic); ok {
			clientSerializers.Delete(client)

			if clientSerializers.Len() == 0 {
				rs.topics.Delete(topic)
			}
		}
	}
}

// Broadcast sends an event to the clients of the topics. It does not wait for
// them. Every client receives the events in the order of the calls.
func (rs *RealtimeService) Broadcast(topicNames []string, data any) {
	event := &broadcastEvent{data: data}

	for _, topicName := range topicNames {
		clientsSerializers, ok := rs.topics.Load(topicName)
		if !ok {
			continue
		}

		for _, client := range clientsSerializers.Keys() {
			serializer, ok := clientsSerializers.Load(client)
			if !ok || serializer == nil {
				continue // The client has just been removed, or it has no serializer.
			}

			rs.mu.Lock()
			box := rs.outboxes[client]
			rs.mu.Unlock()
			if box == nil {
				continue
			}

			if !box.add(queuedEvent{event: event, serializer: serializer}, func(event queuedEvent) {
				rs.send(client, event)
			}) {
				rs.Logger().Errorf("client %s is too slow for the realtime events, closing it", client.ID())
				// Closing can wait for a running write.
				go func() { _ = rs.RemoveClient(client, true) }()
			}
		}
	}
}

// authorizedSerializer is a serializer of a client that can lose its permission.
type authorizedSerializer interface {
	authorize() (ok bool, err error)
}

func (rs *RealtimeService) send(client fs.WSClient, event queuedEvent) {
	if serializer, ok := event.serializer.(authorizedSerializer); ok {
		allowed, err := serializer.authorize()
		if err != nil {
			rs.Logger().Infof("closing the realtime client %s: %v", client.ID(), err)
			rs.removeClient(client)
			_ = closeUnauthorized(client)
			return
		}
		if !allowed {
			return
		}
	}

	msg, err := event.event.message(event.serializer)
	if err != nil {
		// The reason can contain details of the database.
		writeErr := client.Write([]byte("failed to serialize message"), fs.WSMessageText)
		rs.Logger().Errorf("failed to serialize message: %v, write error: %v", err, writeErr)
		return
	}

	if msg == nil {
		return
	}

	if err := client.Write(msg, fs.WSMessageText); err != nil {
		closeErr := rs.RemoveClient(client, true)
		rs.Logger().Errorf("failed to write message to client: %s: %v, close error: %v", client.ID(), err, closeErr)
	}
}

// closeUnauthorized tells the client that connecting again needs a new login or
// another permission.
func closeUnauthorized(client fs.WSClient) error {
	const reason = "not authorized anymore"
	if client, ok := client.(interface {
		CloseWithCode(code fs.WSCloseType, msg string) error
	}); ok {
		return client.CloseWithCode(fs.WSClosePolicyViolation, reason)
	}

	return client.Close(reason)
}

package realtimeservice

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/relationaccess"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
)

func (rs *RealtimeService) Content(c fs.Context, _ any) (any, error) {
	client := c.WSClient()
	serializer, err := rs.createContentSerializer(c)
	if err != nil {
		return nil, client.Close(err.Error())
	}

	rs.AddClient(client, serializer.name, serializer)

	defer func() {
		if err := rs.RemoveClient(client); err != nil {
			c.Logger().Errorf("failed to remove client: %s, err: %v", client.ID(), err)
		}
	}()

	for {
		_, msg, err := client.Read()
		if err != nil {
			if client.IsCloseNormal(err) {
				break
			}

			c.Logger().Errorf("failed to read message: %v", err)
			break
		}

		if err = client.Write(msg, fs.WSMessageText); err != nil {
			c.Logger().Errorf("failed to write message: %v", err)
			break
		}
	}

	return nil, nil
}

// contentTopics returns the topics of an event. A client can subscribe to all
// events or to one, and to all records or to one.
func contentTopics(schemaName string, event WSContentEvent, ids ...any) []string {
	all := "content." + schemaName
	one := all + "." + event.String()
	topics := make([]string, 0, 2+2*len(ids))
	topics = append(topics, all, one)
	for _, id := range ids {
		topics = append(topics, fmt.Sprintf("%s.%v", all, id), fmt.Sprintf("%s.%v", one, id))
	}

	return topics
}

func entityIDs(entities []*entity.Entity) []any {
	return utils.Map(entities, func(e *entity.Entity) any { return e.ID() })
}

type RealtimeCreateData struct {
	Schema *schema.Schema
	ID     any
	Data   *entity.Entity
}

type RealtimeUpdateData struct {
	Schema           *schema.Schema
	Predicates       *[]*db.Predicate
	UpdateData       *entity.Entity
	OriginalEntities []*entity.Entity
	Affected         int
}

type RealtimeDeleteData struct {
	Schema           *schema.Schema
	Predicates       *[]*db.Predicate
	OriginalEntities []*entity.Entity
	Affected         int

	matches filterMatches
}

func (rs *RealtimeService) ContentCreateHook(
	ctx context.Context,
	schema *schema.Schema,
	dataCreate *entity.Entity,
	id any,
) error {
	db.AfterCommit(ctx, func() {
		rs.Broadcast(contentTopics(schema.Name, WSContentEventCreate, id), &RealtimeCreateData{
			Schema: schema,
			ID:     id,
			Data:   dataCreate,
		})
	})

	return nil
}

func (rs *RealtimeService) ContentUpdateHook(
	ctx context.Context,
	schema *schema.Schema,
	predicates *[]*db.Predicate,
	updateData *entity.Entity,
	originalEntities []*entity.Entity,
	affected int,
) error {
	if len(originalEntities) == 0 {
		return nil
	}

	topics := contentTopics(schema.Name, WSContentEventUpdate, entityIDs(originalEntities)...)

	db.AfterCommit(ctx, func() {
		rs.Broadcast(topics, &RealtimeUpdateData{
			Schema:           schema,
			Predicates:       predicates,
			UpdateData:       updateData,
			OriginalEntities: originalEntities,
			Affected:         affected,
		})
	})

	return nil
}

func (rs *RealtimeService) ContentDeleteHook(
	ctx context.Context,
	schema *schema.Schema,
	predicates *[]*db.Predicate,
	originalEntities []*entity.Entity,
	affected int,
) error {
	matches := rs.deletes.take(predicates)
	if len(originalEntities) == 0 {
		return nil
	}

	topics := contentTopics(schema.Name, WSContentEventDelete, entityIDs(originalEntities)...)

	db.AfterCommit(ctx, func() {
		rs.Broadcast(topics, &RealtimeDeleteData{
			Schema:           schema,
			Predicates:       predicates,
			OriginalEntities: originalEntities,
			Affected:         affected,
			matches:          matches,
		})
	})

	return nil
}

type WSContentSerializer struct {
	db         func() db.Client
	schema     *schema.Schema
	event      WSContentEvent
	id         any // the record of the subscription, nil for all records
	name       string
	fields     string
	filter     string
	predicates []*db.Predicate
}

type WSContentSerializeData struct {
	Event WSContentEvent `json:"event"`
	Data  any            `json:"data"`
}

// key identifies the serializers that create the same messages.
func (tc *WSContentSerializer) key() string {
	return strings.Join([]string{tc.name, tc.fields, tc.filter}, "\x00")
}

// selected returns the fields of a deleted record that the client selected.
func (tc *WSContentSerializer) selected(deleted *entity.Entity) *entity.Entity {
	if tc.fields == "" {
		return deleted
	}

	primaryKey := tc.schema.PrimaryKeyName()
	result := entity.New().Set(primaryKey, deleted.ID())
	for field := range strings.SplitSeq(tc.fields, ",") {
		if value, ok := deleted.Data().Get(field); ok && field != primaryKey {
			result.Set(field, value)
		}
	}

	return result
}

func (tc *WSContentSerializer) Serialize(data any) (msg []byte, err error) {
	var event WSContentEvent
	switch data := data.(type) {
	case *RealtimeDeleteData:
		return tc.serializeDelete(data)
	case *RealtimeCreateData:
		event = WSContentEventCreate
	case *RealtimeUpdateData:
		event = WSContentEventUpdate
	default:
		return nil, nil
	}

	var ids []any
	if created, ok := data.(*RealtimeCreateData); ok {
		ids = []any{created.ID}
	} else if updated, ok := data.(*RealtimeUpdateData); ok {
		ids = entityIDs(updated.OriginalEntities)
	}
	if tc.id != nil {
		ids = []any{tc.id}
	}
	if len(ids) == 0 {
		return nil, nil
	}

	query := db.Builder[*entity.Entity](tc.db(), tc.schema.Name)
	if len(tc.fields) > 0 {
		query.Select(strings.Split(tc.fields, ",")...)
	}

	contents, err := query.
		Where(db.In(tc.schema.PrimaryKeyName(), ids)).
		Where(tc.predicates...).
		Get(context.Background())
	if err != nil && !db.IsNotFound(err) {
		return nil, fmt.Errorf("realtime.content: %w", err)
	}

	if len(contents) == 0 {
		return nil, nil
	}

	message := WSContentSerializeData{Event: event, Data: contents}
	if tc.id != nil || event == WSContentEventCreate {
		message.Data = contents[0]
	}

	return json.Marshal(message)
}

func (tc *WSContentSerializer) serializeDelete(data *RealtimeDeleteData) ([]byte, error) {
	deletedEntities := data.OriginalEntities
	if tc.filter != "" {
		matches := data.matches[tc.filter]
		deletedEntities = utils.Filter(deletedEntities, func(e *entity.Entity) bool {
			return matches[fmt.Sprint(e.ID())]
		})
	}

	if len(deletedEntities) == 0 {
		return nil, nil
	}

	if tc.id == nil {
		return json.Marshal(WSContentSerializeData{
			Event: WSContentEventDelete,
			Data:  utils.Map(deletedEntities, tc.selected),
		})
	}

	for _, deleted := range deletedEntities {
		if fmt.Sprint(deleted.ID()) == fmt.Sprint(tc.id) {
			return json.Marshal(WSContentSerializeData{
				Event: WSContentEventDelete,
				Data:  tc.selected(deleted),
			})
		}
	}

	return nil, nil
}

func (rs *RealtimeService) createContentSerializer(c fs.Context) (*WSContentSerializer, error) {
	schemaName := c.Arg("schema")
	event := c.Arg("event", "*")
	rawID := c.Arg("id")
	fields := c.Arg("select")
	filter := c.Arg("filter")
	predicates := make([]*db.Predicate, 0)
	contentEvent := WSContentEventFromString(event)
	topicParts := []string{"content", schemaName}

	if !contentEvent.Valid() {
		return nil, fmt.Errorf("realtime.content: invalid event '%v'", event)
	}

	if event != WSContentEventAll.String() {
		topicParts = append(topicParts, event)
	}

	contentSchema, err := rs.DB().SchemaBuilder().Schema(schemaName)
	if err != nil {
		return nil, fmt.Errorf("realtime.content: schema not found: %v", schemaName)
	}

	// The content API has the same rule.
	if contentSchema.Name == "session" && !c.User().IsRoot() {
		return nil, fmt.Errorf("realtime.content: only root users can access sessions")
	}

	var id any
	if rawID != "" && rawID != "0" {
		if contentSchema.PrimaryField() == nil {
			return nil, fmt.Errorf("realtime.content: %s has no primary field", schemaName)
		}

		if id, err = schema.StringToFieldValue[any](contentSchema.PrimaryField(), rawID); err != nil {
			return nil, fmt.Errorf("realtime.content: invalid id: %w", err)
		}

		topicParts = append(topicParts, fmt.Sprint(id))
	}

	if filter != "" {
		predicates, err = db.CreatePredicatesFromFilterObject(rs.DB().SchemaBuilder(), contentSchema, filter)
		if err != nil {
			return nil, fmt.Errorf("realtime.content: invalid filter: %w", err)
		}
	}

	access := relationaccess.New(c, rs.DB().SchemaBuilder())
	if err := access.Fields(contentSchema, strings.Split(fields, ",")...); err != nil {
		return nil, fmt.Errorf("realtime.content: %w", err)
	}
	if err := access.Predicates(contentSchema, predicates...); err != nil {
		return nil, fmt.Errorf("realtime.content: %w", err)
	}

	return &WSContentSerializer{
		db:         rs.DB,
		schema:     contentSchema,
		event:      contentEvent,
		id:         id,
		name:       strings.Join(topicParts, "."),
		fields:     fields,
		filter:     filter,
		predicates: predicates,
	}, nil
}

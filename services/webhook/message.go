package webhookservice

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

const (
	maxPayloadSize = 256 << 10
	// maxMutationSize limits the payloads of a mutation, for all records and webhooks.
	maxMutationSize = 8 << 20
	timeFormat      = "2006-01-02T15:04:05.000Z07:00"
)

// message is an event before it has an ID. Every webhook gets its own one.
type message struct {
	event    string
	schema   string
	recordID string
	rest     []byte // the payload after the ID
	short    []byte // the same with only the ID of the record as data
}

// messageBody is the payload without the ID.
type messageBody struct {
	Type      string   `json:"type"`
	Schema    string   `json:"schema"`
	CreatedAt string   `json:"created_at"`
	Data      any      `json:"data"`
	Changed   []string `json:"changed,omitzero"` // of an update, also if it is empty
	Truncated bool     `json:"truncated,omitempty"`
}

// newMessage returns the message about a record. Without data, or if it is too large,
// it has only the short form.
func newMessage(
	event string,
	s *schema.Schema,
	now time.Time,
	id any,
	data *entity.Entity,
	changed []string,
) (*message, error) {
	body := messageBody{Type: event, Schema: s.Name, CreatedAt: now.UTC().Format(timeFormat), Data: data, Changed: changed}
	m := &message{event: event, schema: s.Name, recordID: fmt.Sprint(id)}
	var err error
	if data != nil {
		if m.rest, err = encode(body); err != nil {
			return nil, err
		}
	}

	body.Data, body.Truncated = map[string]any{s.PrimaryKeyName(): id}, true
	if m.short, err = encode(body); err != nil {
		return nil, err
	}
	if data == nil || payloadSize(m.rest) > maxPayloadSize {
		m.rest = m.short
	}

	return m, nil
}

// encode returns the payload without the brace at the beginning, which the ID replaces.
func encode(body messageBody) ([]byte, error) {
	content := &bytes.Buffer{}
	encoder := json.NewEncoder(content)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(body); err != nil {
		return nil, err
	}

	return bytes.TrimSuffix(content.Bytes(), []byte("\n"))[1:], nil
}

func payloadSize(rest []byte) int { return len(rest) + len(`{"id":"",`) + len(uuid.UUID{}.String()) }

func payload(id uuid.UUID, rest []byte) string {
	return `{"id":"` + id.String() + `",` + string(rest)
}

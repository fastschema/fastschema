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
	timeFormat     = "2006-01-02T15:04:05.000Z07:00"
)

// message is an event before it has an ID. Every webhook gets its own one.
type message struct {
	event    string
	schema   string
	recordID string
	rest     []byte // the payload after the ID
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
// the message has only the ID of the record.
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
	if data != nil {
		if err := m.encode(body); err != nil {
			return nil, err
		}
		if m.size() <= maxPayloadSize {
			return m, nil
		}
	}

	body.Data, body.Truncated = map[string]any{s.PrimaryKeyName(): id}, true
	return m, m.encode(body)
}

func (m *message) encode(body messageBody) error {
	content := &bytes.Buffer{}
	encoder := json.NewEncoder(content)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(body); err != nil {
		return err
	}

	// Without the brace at the beginning, which the ID replaces.
	m.rest = bytes.TrimSuffix(content.Bytes(), []byte("\n"))[1:]
	return nil
}

func (m *message) size() int { return len(m.rest) + len(`{"id":"",`) + len(uuid.UUID{}.String()) }

func (m *message) payload(id uuid.UUID) string {
	return `{"id":"` + id.String() + `",` + string(m.rest)
}

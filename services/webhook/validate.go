package webhookservice

import (
	stderrors "errors"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/outbound"
	"github.com/fastschema/fastschema/pkg/utils"
)

const (
	maxNameLength = 100
	maxURLLength  = 2000
)

// validate returns the values of the input that are set. The current webhook is nil for
// a new one.
func (ws *WebhookService) validate(input *WebhookInput, current *fs.Webhook) (*entity.Entity, error) {
	if input == nil {
		input = &WebhookInput{}
	}
	if current == nil && (input.Name == nil || input.URL == nil || input.Schemas == nil || input.Events == nil) {
		return nil, errors.UnprocessableEntity("A webhook needs a name, a url, schemas and events")
	}

	data := entity.New()
	if input.Name != nil {
		name := strings.TrimSpace(*input.Name)
		if name == "" || utf8.RuneCountInString(name) > maxNameLength || strings.ContainsFunc(name, unicode.IsControl) {
			return nil, errors.UnprocessableEntity("The name of a webhook must have 1 to %d characters in one line", maxNameLength)
		}
		data.Set("name", name)
	}

	if input.URL != nil {
		target := strings.TrimSpace(*input.URL)
		if err := ws.checkURL(target); err != nil {
			return nil, err
		}
		data.Set("url", target)
	}

	if input.Schemas != nil {
		var known []string
		if current != nil {
			known = current.Schemas // can have schemas that were deleted
		}
		if err := ws.checkSchemas(*input.Schemas, known); err != nil {
			return nil, err
		}
		data.Set("schemas", utils.Unique(*input.Schemas))
	}

	if input.Events != nil {
		if len(*input.Events) == 0 {
			return nil, errors.UnprocessableEntity("A webhook needs at least one event")
		}
		for _, event := range *input.Events {
			if !slices.Contains(contentEvents, event) {
				return nil, errors.UnprocessableEntity("The event '%s' does not exist. Use %s", event, strings.Join(contentEvents, ", "))
			}
		}
		data.Set("events", utils.Unique(*input.Events))
	}

	if input.Active != nil {
		data.Set("active", *input.Active)
		if *input.Active && current != nil && !current.Active {
			data.Set("failures", 0).Set("failing_since", 0).Set("disabled_reason", "").
				Set("activated_at", time.Now().UnixMilli())
		}
	}

	return data, nil
}

func (ws *WebhookService) checkURL(target string) error {
	u, err := url.Parse(target)
	if err != nil || len(target) > maxURLLength {
		return errors.UnprocessableEntity("The URL of the webhook is not valid")
	}

	err = ws.client.CheckURL(u)
	switch {
	case err == nil:
		return nil
	case stderrors.Is(err, outbound.ErrAddressNotAllowed):
		return errors.UnprocessableEntity(
			"The address %s is not public. OUTBOUND_ALLOWED_NETWORKS can allow it", u.Hostname(),
		)
	default:
		return errors.UnprocessableEntity("The URL of a webhook must begin with https:// or http:// and have no user name or password")
	}
}

func (ws *WebhookService) checkSchemas(names, known []string) error {
	if len(names) == 0 {
		return errors.UnprocessableEntity("A webhook needs at least one schema, or \"*\" for all")
	}

	builder := ws.app.DB().SchemaBuilder()
	for _, name := range names {
		if name == allSchemas || slices.Contains(known, name) {
			continue
		}
		if s, err := builder.Schema(name); err != nil || !hasEvents(s) {
			return errors.UnprocessableEntity("There are no events for the schema '%s'", name)
		}
	}

	return nil
}

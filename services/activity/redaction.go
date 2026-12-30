package activityservice

import (
	"net/url"
	"slices"
	"strings"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
)

// redactedPlaceholder replaces the value of any field deemed sensitive.
const redactedPlaceholder = "[REDACTED]"

// defaultRedactFields are case-insensitive substrings that mark a field as
// sensitive. Substring matching catches variants like "password_hash" or
// "user_api_key". Operators can override the list via config (see config phase).
var defaultRedactFields = []string{
	"password",
	"token",
	"secret",
	"api_key",
	"apikey",
	"hash",
	"salt",
	"private_key",
}

// redactor decides which field values to mask before they are persisted.
type redactor struct {
	fields []string
	urls   []string // fields with a URL of which only the host is stored
}

func newRedactor(fields []string) *redactor {
	if len(fields) == 0 {
		fields = defaultRedactFields
	}

	lower := make([]string, 0, len(fields))
	for _, field := range fields {
		if field = strings.ToLower(strings.TrimSpace(field)); field != "" {
			lower = append(lower, field)
		}
	}

	return &redactor{fields: lower}
}

// forSchema returns the redactor for the records of a schema. No configuration makes the
// secrets of webhooks and the hashes of API keys readable. The URLs of webhooks often
// have a token in the path.
func (r *redactor) forSchema(name string) *redactor {
	switch name {
	case fs.APIKeySchema:
		return &redactor{fields: append(slices.Clone(r.fields), "key_hash")}
	case fs.WebhookSchema:
		return &redactor{fields: append(slices.Clone(r.fields), "secret"), urls: []string{"url"}}
	default:
		return r
	}
}

// withoutPath returns the scheme and the host of a URL.
func withoutPath(value string) string {
	u, err := url.Parse(value)
	if err != nil {
		return redactedPlaceholder
	}

	short := u.Scheme + "://" + u.Host
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" {
		short += "/" + redactedPlaceholder
	}

	return short
}

// shouldRedact reports whether a field name matches the sensitive list.
func (r *redactor) shouldRedact(key string) bool {
	k := strings.ToLower(key)
	for _, f := range r.fields {
		if strings.Contains(k, f) {
			return true
		}
	}

	return false
}

// redactValue returns the placeholder for sensitive keys, the value otherwise.
// Values can contain other values, such as related records and "$set" blocks.
func (r *redactor) redactValue(key string, value any) any {
	if r.shouldRedact(key) {
		return redactedPlaceholder
	}
	if text, ok := value.(string); ok && slices.Contains(r.urls, key) {
		return withoutPath(text)
	}

	switch v := value.(type) {
	case *entity.Entity:
		if v == nil {
			return nil
		}
		return r.snapshot(v)
	case []*entity.Entity:
		return utils.Map(v, func(e *entity.Entity) any { return r.redactValue(key, e) })
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = r.redactValue(k, item)
		}
		return out
	case []any:
		return utils.Map(v, func(item any) any { return r.redactValue(key, item) })
	}

	return value
}

// SensitiveNames returns whether a field is not stored because of its name. An empty list
// stands for the default one.
func SensitiveNames(redactFields []string) func(name string) bool {
	return newRedactor(redactFields).shouldRedact
}

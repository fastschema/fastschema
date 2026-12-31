package roleservice

import (
	"strings"
	"time"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/errors"
)

// checkName refuses a name that is empty or of another type, which the database would
// change to a text.
func checkName(data *entity.Entity) error {
	for _, change := range changesOf(data, "name") {
		if change.value == nil || change.block == "$clear" {
			continue
		}
		if _, isText := change.value.(string); !isText {
			return errors.BadRequest("The name of a role must be a text")
		}
	}

	return checkNameNotEmpty(data)
}

func checkNameNotEmpty(data *entity.Entity) error {
	for _, change := range changesOf(data, "name") {
		name, isText := change.value.(string)
		if isText && change.block != "$clear" && strings.TrimSpace(name) == "" {
			return errors.BadRequest("The name of a role must not be empty")
		}
	}

	return nil
}

// checkDeletionTime refuses a value that is no time. Nobody could list the roles with it.
func checkDeletionTime(data *entity.Entity) error {
	for _, change := range changesOf(data, entity.FieldDeletedAt) {
		if change.block == "$clear" || change.block != "$add" && (change.value == nil || isTime(change.value)) {
			continue
		}
		return errors.BadRequest("The value of deleted_at must be a time or null")
	}

	return nil
}

// isTime reports whether a value has one of the formats that the API accepts. JSON only has
// times with four digits for the year, in UTC.
func isTime(value any) bool {
	text, _ := value.(string)
	for _, layout := range []string{time.RFC3339, time.DateTime} {
		if t, err := time.Parse(layout, text); err == nil {
			year := t.UTC().Year()
			return year >= 0 && year <= 9999
		}
	}

	return false
}

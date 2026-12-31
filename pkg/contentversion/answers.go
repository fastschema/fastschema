package contentversion

import (
	"time"

	"github.com/google/uuid"
)

// Info is what the API tells about a version.
type Info struct {
	Number       int64      `json:"number"`
	Action       string     `json:"action"`
	RestoredFrom int64      `json:"restored_from"`
	ActorID      *uuid.UUID `json:"actor_id"`
	ActorType    string     `json:"actor_type"`
	Size         *int64     `json:"size,omitempty"` // only for root users, it tells something about hidden fields
	CreatedAt    *time.Time `json:"created_at"`
}

// List is a page of the versions of a record.
type List struct {
	Total       uint    `json:"total"`
	PerPage     uint    `json:"per_page"`
	CurrentPage uint    `json:"current_page"`
	LastPage    uint    `json:"last_page"`
	Items       []*Info `json:"items"`
}

// Skipped is a field of a version that is not shown or not restored.
type Skipped struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// The reasons for a skipped field.
const (
	SkippedRemoved      = "field_removed"   // the schema does not have it anymore
	SkippedNotInVersion = "not_in_version"  // it was added later, or the version did not store it
	SkippedExcluded     = "excluded"        // versions do not store it anymore
	SkippedHidden       = "hidden"          // the caller cannot see it
	SkippedType         = "type_changed"    // the value does not fit the type of the field
	SkippedInvalid      = "invalid"         // the field does not allow the value anymore
	SkippedRelated      = "related_missing" // some or all of the related records are gone
	SkippedChanged      = "changed"         // a setter or a hook has stored another value
)

// Version is a version with its data, which are null if it was too large to be stored.
type Version struct {
	*Info

	Data    map[string]any `json:"data"`
	Skipped []*Skipped     `json:"skipped,omitempty"`
}

type Change struct {
	Old any `json:"old"`
	New any `json:"new"`
}

// Changes is the difference between two versions.
type Changes struct {
	Changes map[string]*Change `json:"changes"`
	Changed []string           `json:"changed"`
	Skipped []*Skipped         `json:"skipped,omitempty"`
	// NotStored is true if fields have changed whose values are in no version. NotStoredFields
	// are the excluded ones of them that the caller can see.
	NotStored       bool     `json:"not_stored,omitempty"`
	NotStoredFields []string `json:"not_stored_fields,omitempty"`
}

// Restored is the answer for a restore. Fields that already have the value of the version are
// in none of the lists.
type Restored struct {
	Version  int64      `json:"version"` // the newest version of the record
	Restored []string   `json:"restored"`
	Skipped  []*Skipped `json:"skipped"`
}

// Deleted is the answer after the versions of a record were deleted.
type Deleted struct {
	Deleted int `json:"deleted"`
}

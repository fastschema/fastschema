package fs

import (
	"time"

	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

const (
	// ContentVersionSchema is the name of the schema of ContentVersion. It is not available
	// in the content API, for anyone: the routes for the versions of a record are.
	ContentVersionSchema = "_content_version"
	ContentVersionTable  = "_content_versions"
)

// The actions of a version of a record.
const (
	// ContentVersionBaseline is the state from before the first change that was recorded.
	ContentVersionBaseline = "baseline"
	ContentVersionCreate   = "create"
	ContentVersionUpdate   = "update"
	ContentVersionRestore  = "restore"
)

// ContentVersion is a record as it was after a change. It is not a version of a schema,
// which is a SchemaVersion.
type ContentVersion struct {
	_  any       `json:"-" fs:"name=_content_version;namespace=_content_versions;label_field=record_id;disable_timestamp"`
	ID uuid.UUID `json:"id" fs:"type=uuid"`

	// Table is the table of the record and not the name of its schema: the history belongs
	// to the rows. A schema that gets another name keeps it, and a table that gets another
	// name takes it along in the same migration.
	//
	// Two tables or keys can differ only in case, so MySQL must not ignore it.
	Table    string `json:"table_name" fs:"size=255" fs.db:"{'collation': 'utf8mb4_bin'}"`
	RecordID string `json:"record_id" fs:"size=255" fs.db:"{'collation': 'utf8mb4_bin'}"`
	Number   int64  `json:"number"` // 1, 2, 3 for every record, but see SameData

	Action string `json:"action" fs:"size=20"`
	// Draft is always false. It is for records that are not published.
	Draft        bool       `json:"draft"`
	RestoredFrom int64      `json:"restored_from"` // the number of another version, or 0
	ActorID      *uuid.UUID `json:"actor_id" fs:"type=uuid;optional"`
	ActorType    string     `json:"actor_type" fs:"size=20"`

	// Data is a JSON object with the values as they are in the table. It is empty if it was
	// too large, but Size is still its number of bytes, and Hash its SHA-256.
	Data string `json:"data" fs:"type=text"`
	// NotStored is a JSON list of the fields that have changed although no version has them: the
	// key of an excluded field, and "" for the other ones.
	NotStored string `json:"not_stored" fs:"type=text"`
	// SameData is true if only fields have changed that no version has. The next version of this
	// kind replaces it, so that a counter does not fill the history with equal versions.
	SameData  bool       `json:"same_data"`
	Size      int64      `json:"size"`
	Hash      string     `json:"hash" fs:"size=64"`
	CreatedAt *time.Time `json:"created_at"`
}

func (v ContentVersion) Schema() *schema.Schema {
	return &schema.Schema{
		Fields: []*schema.Field{},
		DB: &schema.SchemaDB{
			Indexes: []*schema.SchemaDBIndex{
				// The key lets only one process store the next version of a record.
				{
					Name:    "idx_content_version_record_number",
					Unique:  true,
					Columns: []string{"table_name", "record_id", "number"},
				},
				{
					Name:    "idx_content_version_created",
					Columns: []string{"created_at"},
				},
			},
		},
	}
}

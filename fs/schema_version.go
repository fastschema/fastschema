package fs

import "github.com/fastschema/fastschema/schema"

const (
	// SchemaVersionSchema is the name of the schema of SchemaVersion. It is not available
	// in the content API, for anyone.
	SchemaVersionSchema = "_schema_version"
	SchemaVersionTable  = "_schema_versions"
)

// SchemaVersion has all schemas that are not part of the code, as they were after a change.
// The current version is the highest one that is applied. The times are in milliseconds
// since 1970 of the clock of the database.
type SchemaVersion struct {
	_       any    `json:"-" fs:"name=_schema_version;namespace=_schema_versions;label_field=state;primary_field=version;disable_timestamp"`
	Version int64  `json:"version" fs.db:"{'increment': false}"` // the key lets only one process store the next one
	State   string `json:"state" fs:"size=20"`                   // pending, applied or failed

	// Schemas is a JSON object with the content of the schema files by their names. It is
	// text, so that all databases store the same bytes, which Checksum is made of.
	Schemas  string `json:"schemas" fs:"type=text"`
	Checksum string `json:"checksum" fs:"size=64"`
	// Changes are the renames that lead to this version, which another process needs to
	// complete an interrupted migration.
	Changes string `json:"changes" fs:"type=text"`

	SystemChecksum string `json:"system_checksum" fs:"size=64"` // of the schemas in the code
	AppVersion     string `json:"app_version" fs:"size=64"`
	Source         string `json:"source" fs:"size=20"` // files, import, api or cli
	CreatedBy      string `json:"created_by" fs:"size=36"`

	// Owner is the process that makes a pending version. If LeaseUntil has passed, it has
	// stopped without an end of the migration.
	Owner      string `json:"owner" fs:"size=36"`
	LeaseUntil int64  `json:"lease_until"`

	Error     string `json:"error" fs:"type=text"`
	CreatedAt int64  `json:"created_at"`
	AppliedAt int64  `json:"applied_at"`
}

func (v SchemaVersion) Schema() *schema.Schema {
	return &schema.Schema{Fields: []*schema.Field{}}
}

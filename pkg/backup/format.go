// Package backup writes and reads complete copies of the database of an app.
//
// A backup is a tar file that is compressed with gzip and encrypted with a passphrase. It
// has the file backup.json, then the rows of the tables as JSON lines in files of about a
// megabyte, and at the end manifest.json with their checksums.
package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/fastschema/fastschema/schema"
)

const (
	// FormatVersion changes if an older app cannot read the backups anymore.
	FormatVersion = 1
	formatName    = "fastschema-backup"

	// Extension says how to open a backup without the app.
	Extension = ".tar.gz.age"

	infoFile     = "backup.json"
	manifestFile = "manifest.json"
)

// The limits protect the reader from a file that was made to use all memory or disk space.
// The writer makes no file that goes over them.
const (
	partSize = 1 << 20 // a part ends after the row that reaches it

	maxInfoSize  = 64 << 20 // of backup.json and manifest.json
	maxDenseInfo = 4 << 20  // a larger one needs a file with as many bytes, because it needs much memory
	maxTables    = 10_000
	maxExpansion = 500 // how many times larger than the compressed data the content can be
)

var (
	// maxRowSize is for the JSON of a row. A larger one needs a file with as many bytes.
	maxRowSize = 256 << 20
	// minExpansion is the size of the content from which on maxExpansion counts.
	minExpansion int64 = 1 << 30

	errTooDense = errors.New("the content is more than 500 times larger than the compressed file")
)

// Info is the content of backup.json.
type Info struct {
	Format        string    `json:"format"`
	FormatVersion int       `json:"format_version"`
	AppVersion    string    `json:"app_version"`
	Database      string    `json:"database"` // sqlite3, mysql (also for MariaDB) or postgres
	CreatedAt     time.Time `json:"created_at"`
	// UploadedFiles is false, because a backup only has the records of the files.
	UploadedFiles bool `json:"uploaded_files"`
	// Schemas has the content of the schema files by their names.
	Schemas     map[string]json.RawMessage `json:"schemas"`
	Tables      []*Table                   `json:"tables"`
	NotIncluded NotIncluded                `json:"not_included"`
}

// Table describes the rows of a table. A row is an array with a value for each column.
type Table struct {
	Name    string   `json:"name"`
	Columns []Column `json:"columns"`
}

// Column has the type of the field that it belongs to.
type Column struct {
	Name string           `json:"name"`
	Type schema.FieldType `json:"type"`
}

// NotIncluded names what is in the database but not in the backup.
type NotIncluded struct {
	// Tables and Columns belong to no schema, for example those of removed fields. A
	// column is written as "table.column".
	Tables  []string `json:"tables"`
	Columns []string `json:"columns"`
	// LeftOut are tables of the app whose rows must not be restored.
	LeftOut []LeftOut `json:"left_out"`
}

// LeftOut is a table that is empty after a restore.
type LeftOut struct {
	Table  string `json:"table"`
	Reason string `json:"reason"`
}

// Manifest is the content of manifest.json.
type Manifest struct {
	InfoSHA256 string  `json:"info_sha256"`
	Tables     []Count `json:"tables"`
	// Problems are values that the same kind of database would refuse at a restore. They
	// are in the backup, and other databases can perhaps store them.
	Problems []Problem `json:"problems,omitempty"`
}

// Count describes the lines of a table.
type Count struct {
	Name   string `json:"name"`
	Rows   int64  `json:"rows"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// Rows returns the number of rows of all tables.
func (m *Manifest) Rows() (rows int64) {
	for _, table := range m.Tables {
		rows += table.Rows
	}

	return rows
}

// partFile uses numbers, because the name of a table can have any character.
func partFile(table, part int) string {
	return fmt.Sprintf("tables/%05d/%08d.jsonl", table, part)
}

func parseInfo(content []byte) (*Info, error) {
	version := struct {
		Format        string `json:"format"`
		FormatVersion int    `json:"format_version"`
		AppVersion    string `json:"app_version"`
	}{}
	if err := json.Unmarshal(content, &version); err != nil || version.Format != formatName {
		return nil, errors.New("the file is not a backup of FastSchema")
	}
	// A later version can have a value here that this one cannot read.
	if version.FormatVersion != FormatVersion {
		return nil, fmt.Errorf("the backup has the format %d, but this version of FastSchema can only read the format %d. "+
			"Use version %s or a later one", version.FormatVersion, FormatVersion, version.AppVersion)
	}

	info := &Info{}
	if err := json.Unmarshal(content, info); err != nil {
		return nil, fmt.Errorf("%s: %w", infoFile, err)
	}
	if len(info.Tables) > maxTables {
		return nil, fmt.Errorf("the backup has %d tables, the limit is %d", len(info.Tables), maxTables)
	}
	names := map[string]bool{}
	for _, table := range info.Tables {
		if table == nil || table.Name == "" || len(table.Columns) == 0 || names[table.Name] {
			return nil, fmt.Errorf("%s: a table has no name, no columns or is there twice", infoFile)
		}
		names[table.Name] = true
	}

	return info, nil
}

// expansion checks how much larger the content is than the compressed data.
func expansion(compressed, content int64) error {
	if content > minExpansion && content/maxExpansion > compressed {
		return errTooDense
	}

	return nil
}

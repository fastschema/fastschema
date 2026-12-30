// Package contentversion carries what a request wants from the history of a record to the code
// that stores its next version, and has the answers of the API about versions.
package contentversion

import (
	"context"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
)

// A string, because fs.Context.Local takes no other key.
const contextKey = "fastschema.content.version"

// Request is about one mutation of one record. The hooks of the mutation can change other
// records, and also the same one again.
type Request struct {
	Schema   string
	RecordID string         // the key as it is stored, which can differ from the one in the URL
	Data     *entity.Entity // the data of the update, by which it is found, or nil for a delete

	// Base is the version that the client has changed, or nil. If the record has another one
	// by now, the mutation fails with a conflict. 0 stands for a record without versions.
	Base *int64
	// RestoredFrom is the version that the update restores, or 0.
	RestoredFrom int64

	// Number is set to the version of the record after the update.
	Number int64
	done   bool
}

// Set stores the request until the end of the HTTP request.
func Set(c fs.Context, request *Request) {
	c.Local(contextKey, request)
}

// Get returns the request if it is about a record of the schema, or nil.
func Get(ctx context.Context, schemaName string) *Request {
	if ctx == nil {
		return nil
	}

	request, ok := ctx.Value(contextKey).(*Request)
	if !ok || request == nil || request.Schema != schemaName {
		return nil
	}

	return request
}

// IsRestore reports whether an update with this data restores a version.
func IsRestore(ctx context.Context, data *entity.Entity) bool {
	request, ok := ctx.Value(contextKey).(*Request)

	return ok && request != nil && request.RestoredFrom > 0 && request.Data == data
}

// Take reports whether the request is about this mutation and not about one of a hook. It can
// be taken once.
func (r *Request) Take(mutation *db.RecordedMutation) bool {
	action := db.MutationUpdate
	if r.Data == nil {
		action = db.MutationDelete
	}
	if r.done || mutation.Action != action || r.Data != nil && mutation.Data != r.Data {
		return false
	}
	r.done = true

	return true
}

// Follow is for a hook that has changed the record. The client has not seen its version, but it
// is no change by somebody else, unless there was one before it.
func (r *Request) Follow(before, after int64) {
	switch {
	case r.done && r.Number == before:
		r.Number = after
	case !r.done && r.Base != nil && *r.Base == before:
		r.Base = &after
	}
}

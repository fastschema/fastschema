// Package contentversion carries what a request wants from the history of a record to the code
// that stores its next version.
package contentversion

import (
	"context"

	"github.com/fastschema/fastschema/fs"
)

// A string, because fs.Context.Local takes no other key.
const contextKey = "fastschema.content.version"

// Request is about one record. The hooks of its update can change other ones.
type Request struct {
	Schema   string
	RecordID string
	// Base is the version that the client has changed, or nil. If the record has another one
	// by now, the update fails with a conflict. 0 stands for a record without versions.
	Base *int64
	// RestoredFrom is the version that the update restores, or 0.
	RestoredFrom int64

	// Number is set to the version of the record after the update.
	Number int64
	used   bool
}

// Set stores the request until the end of the HTTP request.
func Set(c fs.Context, request *Request) {
	c.Local(contextKey, request)
}

// Get returns the request for a record, or nil.
func Get(ctx context.Context, schemaName, recordID string) *Request {
	if ctx == nil {
		return nil
	}

	request, ok := ctx.Value(contextKey).(*Request)
	if !ok || request == nil || request.Schema != schemaName || request.RecordID != recordID {
		return nil
	}

	return request
}

// Take is Get for the first update of the record. Its hooks can update the record again,
// which is not what the client has asked for.
func Take(ctx context.Context, schemaName, recordID string) *Request {
	request := Get(ctx, schemaName, recordID)
	if request == nil || request.used {
		return nil
	}
	request.used = true

	return request
}

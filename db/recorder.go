package db

import (
	"context"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/schema"
)

// MutationAction is the kind of a mutation. Deleting records softly is a delete.
type MutationAction string

const (
	MutationCreate MutationAction = "create"
	MutationUpdate MutationAction = "update"
	MutationDelete MutationAction = "delete"
)

// RecordedMutation is what a MutationRecorder gets to know about a mutation.
type RecordedMutation struct {
	Schema *schema.Schema
	Action MutationAction
	// ID is the primary key of a created record.
	ID any
	// Data is the data of a create or an update, as the hooks get it.
	Data *entity.Entity
	// Originals are the records before an update or a delete.
	Originals []*entity.Entity
}

// MutationRecorder stores something about a mutation that must be there if, and only
// if, the mutation is stored, such as a message to send. A mutation without a
// transaction gets one for its statement and the recorders. It ends before the hooks
// after the mutation run, so nothing changes for them.
type MutationRecorder interface {
	// Records returns whether the recorder needs mutations like this one. It is called
	// for every mutation, so it must be fast.
	Records(s *schema.Schema, action MutationAction) bool
	// Record runs in the transaction tx: after a record is created, after records are
	// updated and before they are deleted. An error undoes the mutation.
	Record(ctx context.Context, tx Client, mutation *RecordedMutation) error
}

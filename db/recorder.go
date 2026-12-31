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
	// Nested is true in a transaction that was open before the mutation. It can have read
	// something already, and MySQL shows it the same state again.
	Nested bool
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

// MutationPreparer is a MutationRecorder that needs the records of an update or a delete as
// they are right before the statement. RecordedMutation.Originals does not show that: they are
// read before the transaction, and they have neither relations nor what getters hide.
type MutationPreparer interface {
	MutationRecorder
	// Prepare is called for updates and deletes instead of Record. It runs in the transaction
	// tx before the statement. IDs are the primary keys of the records, which no other
	// transaction can change until this one ends. The function that it returns runs after the
	// statement and can be nil. An error undoes the mutation.
	Prepare(ctx context.Context, tx Client, mutation *RecordedMutation, ids []any) (
		record func(ctx context.Context) error, err error)
}

// MutationObserver is a MutationRecorder that also needs to know when a mutation that it
// records runs, for example to keep other work off the database meanwhile.
type MutationObserver interface {
	// Begin is called before the statement. The function that it returns is called after
	// the transaction of the recorders, also if the mutation has failed. If the mutation
	// is part of a larger transaction, that one can go on.
	Begin(mutation *RecordedMutation) (end func())
}

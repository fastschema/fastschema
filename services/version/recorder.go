package versionservice

import (
	"context"
	"fmt"
	"slices"
	"time"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auditlog"
	"github.com/fastschema/fastschema/pkg/contentversion"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

// CodeConflict is the code of the answer for an update of an older version.
const CodeConflict = "version_conflict"

// maxTries is how often the next number of a record is looked for.
const maxTries = 3

var (
	_ db.MutationRecorder = (*VersionService)(nil)
	_ db.MutationPreparer = (*VersionService)(nil)
)

// Records implements db.MutationRecorder. Records that are deleted softly keep their history.
func (vs *VersionService) Records(s *schema.Schema, action db.MutationAction) bool {
	return versionsEnabled(s) && (action != db.MutationDelete || !vs.app.DB().Config().UseSoftDeletes)
}

// notSaved explains why a change was undone. Errors with a status are for the client.
func notSaved(err error) error {
	var status *errors.Error
	if err == nil || errors.As(err, &status) && status.Status != 0 {
		return err
	}

	return fmt.Errorf("the change is not saved, because its version cannot be stored: %w", err)
}

// Record implements db.MutationRecorder for new records.
func (vs *VersionService) Record(ctx context.Context, tx db.Client, mutation *db.RecordedMutation) error {
	if mutation.Action != db.MutationCreate {
		return nil
	}

	return notSaved(func() error {
		u, ids := vs.newUpdate(ctx, tx, mutation), []any{mutation.ID}
		// The key can be one of a record that was deleted without the app.
		before, err := newest(ctx, tx, u.table, recordKeys(ids), false)
		if err != nil {
			return err
		}
		if len(before) > 0 {
			if err := forget(ctx, tx, u.table, recordKeys(ids)); err != nil {
				return err
			}
		}
		u.newest = map[string]*fs.ContentVersion{}

		return u.store(ctx, ids, fs.ContentVersionCreate)
	}())
}

// Prepare implements db.MutationPreparer. A record without a version gets one with its state
// from before the update. The history of deleted records is deleted.
func (vs *VersionService) Prepare(
	ctx context.Context,
	tx db.Client,
	mutation *db.RecordedMutation,
	ids []any,
) (func(ctx context.Context) error, error) {
	u := vs.newUpdate(ctx, tx, mutation)
	if mutation.Action == db.MutationDelete {
		return nil, notSaved(forget(ctx, tx, u.table, recordKeys(ids)))
	}

	if err := u.prepare(ctx, ids); err != nil {
		return nil, notSaved(err)
	}

	return func(ctx context.Context) error { return notSaved(u.record(ctx, ids)) }, nil
}

// update stores the versions of one mutation.
type update struct {
	vs     *VersionService
	tx     db.Client
	schema *schema.Schema
	table  string
	now    time.Time

	actorID   *uuid.UUID
	actorType string
	request   *contentversion.Request // for one of the records, or nil

	newest    map[string]*fs.ContentVersion // by the record
	baselines map[string]bool               // the records that got their first version here
}

func (vs *VersionService) newUpdate(ctx context.Context, tx db.Client, mutation *db.RecordedMutation) *update {
	u := &update{
		vs: vs, tx: tx, schema: mutation.Schema, table: mutation.Schema.Namespace,
		// Not every database stores a part of a second.
		now: time.Now().UTC().Truncate(time.Second), actorType: fs.ActivityActorSystem, baselines: map[string]bool{},
	}
	if actor := auditlog.ActorFromContext(ctx); actor != nil {
		u.actorID, u.actorType = actor.UserID, actor.UserType
	}

	return u
}

func (u *update) prepare(ctx context.Context, ids []any) (err error) {
	if len(ids) == 1 {
		u.request = contentversion.Take(ctx, u.schema.Name, RecordKey(ids[0]))
	}
	if u.newest, err = newest(ctx, u.tx, u.table, recordKeys(ids), false); err != nil {
		return err
	}
	if err := u.checkBase(); err != nil {
		return err
	}

	unknown := slices.DeleteFunc(slices.Clone(ids), func(id any) bool { return u.newest[RecordKey(id)] != nil })
	author, authorType := u.actorID, u.actorType
	u.actorID, u.actorType = nil, fs.ActivityActorSystem // nobody knows who has made this state
	defer func() { u.actorID, u.actorType = author, authorType }()
	if err := u.store(ctx, unknown, fs.ContentVersionBaseline); err != nil {
		return err
	}
	for _, id := range unknown {
		u.baselines[RecordKey(id)] = true
	}

	return nil
}

// checkBase compares the version that the client has changed with the newest one.
func (u *update) checkBase() error {
	if u.request == nil {
		return nil
	}

	current := u.newest[u.request.RecordID]
	if current != nil {
		u.request.Number = current.Number
	}
	if u.request.Base == nil || *u.request.Base == u.request.Number {
		return nil
	}

	return Conflict(current)
}

// Conflict tells who has changed the record and when. The version is nil if there is none.
func Conflict(current *fs.ContentVersion) error {
	err := errors.Conflict("The record was changed since it was loaded. Nothing is saved")
	err.Code = CodeConflict
	if current == nil {
		return err.WithData(fs.Map{"version": 0})
	}

	return err.WithData(fs.Map{
		"version": current.Number, "actor_id": current.ActorID, "actor_type": current.ActorType, "created_at": current.CreatedAt,
	})
}

// record stores the records as they are after the statement.
func (u *update) record(ctx context.Context, ids []any) error {
	action := fs.ContentVersionUpdate
	if u.request != nil && u.request.RestoredFrom > 0 {
		action = fs.ContentVersionRestore
	}
	if err := u.store(ctx, ids, action); err != nil {
		return err
	}
	if u.request != nil && u.newest[u.request.RecordID] != nil {
		u.request.Number = u.newest[u.request.RecordID].Number
	}

	// An update that has changed nothing needs no version of the state before.
	unchanged := []string{}
	for record := range u.baselines {
		if version := u.newest[record]; version != nil && version.Action == fs.ContentVersionBaseline {
			unchanged = append(unchanged, record)
		}
	}
	if len(unchanged) > 0 {
		if u.request != nil {
			u.request.Number = 0
		}
		return forget(ctx, u.tx, u.table, unchanged)
	}

	return nil
}

// store adds a version for each record that is not equal to its newest one.
func (u *update) store(ctx context.Context, ids []any, action string) error {
	for chunk := range slices.Chunk(ids, readSize) {
		snapshots, err := u.vs.snapshots(ctx, u.tx, u.schema, chunk)
		if err != nil {
			return err
		}

		versions := make([]*fs.ContentVersion, 0, len(chunk))
		for _, id := range chunk {
			record := RecordKey(id)
			snapshot := snapshots[record]
			if snapshot == nil {
				continue // a trigger or a hook has removed it
			}
			version, err := u.next(record, snapshot, action)
			if err != nil {
				return err
			}
			if version != nil {
				versions = append(versions, version)
			}
		}
		if err := u.insert(ctx, versions); err != nil {
			return err
		}
	}

	return nil
}

// next returns nil if an update has not changed what a version has.
func (u *update) next(record string, s *snapshot, action string) (*fs.ContentVersion, error) {
	number, before := int64(1), u.newest[record]
	if before != nil {
		if action == fs.ContentVersionUpdate && before.Hash == s.hash {
			return nil, nil
		}
		number = before.Number + 1
	}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	version := &fs.ContentVersion{
		ID: id, Table: u.table, RecordID: record, Number: number, Action: action,
		ActorID: u.actorID, ActorType: u.actorType, Size: int64(len(s.data)), Hash: s.hash, CreatedAt: &u.now,
	}
	if len(s.data) <= u.vs.config.MaxSize() {
		version.Data = string(s.data)
	}
	if u.request != nil && action == fs.ContentVersionRestore {
		version.RestoredFrom = u.request.RestoredFrom
	}

	return version, nil
}

// insert stores the versions and removes the ones over the limit.
func (u *update) insert(ctx context.Context, versions []*fs.ContentVersion) error {
	for _, batch := range batches(versions) {
		if err := u.insertBatch(ctx, batch); err != nil {
			return err
		}
	}

	old, keep := map[string]int64{}, u.vs.keep(u.schema)
	for _, version := range versions {
		version.Data = "" // an update of many records must not keep all of them in memory
		u.newest[version.RecordID] = version
		if version.Number > keep {
			old[version.RecordID] = version.Number - keep
		}
	}

	return prune(ctx, u.tx, u.table, old)
}

// insertBatch takes later numbers if some are used. The records are locked, but on MySQL a
// transaction that has read something before the lock does not see the newest versions.
func (u *update) insertBatch(ctx context.Context, batch []*fs.ContentVersion) error {
	for try := 1; ; try++ {
		err := insert(ctx, u.tx, batch)
		if err == nil || !isTaken(err) {
			return err
		}

		records := make([]string, 0, len(batch))
		for _, version := range batch {
			records = append(records, version.RecordID)
		}
		// PostgreSQL refuses everything after a failed statement.
		if try == maxTries || u.tx.Dialect() == dialect.Postgres {
			return Conflict(u.newest[records[0]])
		}

		current, err := newest(ctx, u.tx, u.table, records, true)
		if err != nil {
			return err
		}
		if u.request != nil && u.request.Base != nil && current[u.request.RecordID] != nil {
			return Conflict(current[u.request.RecordID])
		}
		for _, version := range batch {
			if before := current[version.RecordID]; before != nil {
				version.Number = before.Number + 1
			}
		}
	}
}

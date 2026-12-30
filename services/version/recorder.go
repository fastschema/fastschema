package versionservice

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"time"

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

var (
	_ db.MutationRecorder = (*VersionService)(nil)
	_ db.MutationPreparer = (*VersionService)(nil)
)

// Records implements db.MutationRecorder.
func (vs *VersionService) Records(s *schema.Schema, _ db.MutationAction) bool {
	return versionsEnabled(s)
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
		// Nobody else can have stored versions of a new record. On MySQL, a locking read of no
		// row locks the gap, and two transactions with the same gap cannot insert anything.
		u.store.lock, u.reader.store.lock = false, false
		// The key can be one of a record that was deleted without the app.
		before, err := u.store.newest(ctx, u.table, recordKeys(ids))
		if err != nil {
			return err
		}
		if len(before) > 0 {
			if err := u.store.forget(ctx, u.table, recordKeys(ids)); err != nil {
				return err
			}
		}
		snapshots, _, err := u.reader.snapshots(ctx, ids)
		if err != nil {
			return err
		}
		snapshot := snapshots[RecordKey(mutation.ID)]
		if snapshot == nil {
			return nil // a trigger has removed it
		}

		return u.insert(ctx, []*fs.ContentVersion{u.next(RecordKey(mutation.ID), snapshot, fs.ContentVersionCreate)})
	}())
}

// Prepare implements db.MutationPreparer. If the newest version of a record is not its state from
// before the update, that one is stored first. The history of deleted records is deleted, except
// for the ones that are deleted softly.
func (vs *VersionService) Prepare(
	ctx context.Context,
	tx db.Client,
	mutation *db.RecordedMutation,
	ids []any,
) (func(ctx context.Context) error, error) {
	u := vs.newUpdate(ctx, tx, mutation)
	u.setRequest(contentversion.Get(ctx, mutation.Schema.Name), mutation, ids)
	if mutation.Action == db.MutationDelete {
		if u.request != nil && u.request.Base != nil {
			if err := u.readNewest(ctx, ids); err != nil {
				return nil, notSaved(err)
			}
		}
		if tx.Config().UseSoftDeletes {
			return nil, nil
		}
		return nil, notSaved(u.store.forget(ctx, u.table, recordKeys(ids)))
	}

	if err := u.prepare(ctx, ids); err != nil {
		return nil, notSaved(err)
	}

	return func(ctx context.Context) error { return notSaved(u.record(ctx, ids)) }, nil
}

// update stores the versions of one mutation.
type update struct {
	vs     *VersionService
	store  store
	reader *reader
	schema *schema.Schema
	table  string
	now    time.Time

	actorID   *uuid.UUID
	actorType string
	request   *contentversion.Request // for the record of this mutation, or nil
	outer     *contentversion.Request // the same if this is the mutation of a hook
	former    int64                   // the number of the version of that record before the mutation

	before    map[string]*snapshotState     // the records before the statement
	newest    map[string]*fs.ContentVersion // by the record, without the data
	baselines map[string]*baseline          // the states that were stored before the statement
}

// baseline is a version that is only needed if the statement changes the record.
type baseline struct {
	version  *fs.ContentVersion
	previous *fs.ContentVersion // or nil
}

func (vs *VersionService) newUpdate(ctx context.Context, tx db.Client, mutation *db.RecordedMutation) *update {
	u := &update{
		vs: vs, store: store{tx, mutation.Nested}, schema: mutation.Schema, table: tableName(tx, mutation.Schema),
		// Not every database stores a part of a second.
		now: time.Now().UTC().Truncate(time.Second), actorType: fs.ActivityActorSystem,
		before: map[string]*snapshotState{}, newest: map[string]*fs.ContentVersion{}, baselines: map[string]*baseline{},
	}
	u.reader = vs.newReader(u.store, u.schema)
	if actor := auditlog.ActorFromContext(ctx); actor != nil {
		u.actorID, u.actorType = actor.UserID, actor.UserType
	}

	return u
}

func (u *update) setRequest(request *contentversion.Request, mutation *db.RecordedMutation, ids []any) {
	if request == nil {
		return
	}
	// A hook of a delete can delete other records of the schema before the one of the request.
	if !slices.Contains(recordKeys(ids), request.RecordID) {
		return
	}
	if request.Take(mutation) {
		u.request = request
	} else {
		u.outer = request
	}
}

// readNewest reads the newest versions and compares the one that the client has changed.
func (u *update) readNewest(ctx context.Context, ids []any) (err error) {
	if u.newest, err = u.store.newest(ctx, u.table, recordKeys(ids)); err != nil {
		return err
	}
	if u.outer != nil {
		u.former = numberOf(u.newest[u.outer.RecordID])
	}
	if u.request == nil || u.request.Base == nil {
		return nil
	}
	if newest := u.newest[u.request.RecordID]; *u.request.Base != numberOf(newest) {
		return Conflict(newest)
	}

	return nil
}

func numberOf(version *fs.ContentVersion) int64 {
	if version == nil {
		return 0
	}

	return version.Number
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

// prepare reads the records before the statement.
func (u *update) prepare(ctx context.Context, ids []any) error {
	if err := u.readNewest(ctx, ids); err != nil {
		return err
	}

	// Nobody knows who has made these states.
	author, authorType := u.actorID, u.actorType
	u.actorID, u.actorType = nil, fs.ActivityActorSystem
	defer func() { u.actorID, u.actorType = author, authorType }()
	for group, done := range inGroups(ids, u.newest) {
		snapshots, size, err := u.reader.snapshots(ctx, group)
		if err != nil {
			return err
		}
		done(size)
		unknown, err := u.unknown(ctx, snapshots)
		if err != nil {
			return err
		}

		versions := make([]*fs.ContentVersion, 0, len(unknown))
		for _, record := range unknown {
			version := u.next(record, snapshots[record], fs.ContentVersionBaseline)
			u.baselines[record] = &baseline{version: version, previous: u.newest[record]}
			versions = append(versions, version)
		}
		if err := u.insert(ctx, versions); err != nil {
			return err
		}
		for record, snapshot := range snapshots {
			// An update of many records must not keep all of them in memory.
			u.before[record] = &snapshotState{hash: snapshot.hash, rest: snapshot.rest}
		}
	}

	return nil
}

// unknown returns the records whose state is not the one of their newest version.
func (u *update) unknown(ctx context.Context, snapshots map[string]*snapshot) ([]string, error) {
	records, others := []string{}, []*fs.ContentVersion{}
	for record, snapshot := range snapshots {
		if version := u.newest[record]; version == nil {
			records = append(records, record)
		} else if version.Hash != snapshot.hash {
			others = append(others, version)
		}
	}
	if len(others) == 0 {
		return records, nil
	}

	// The hash is also another one after a change of the schema.
	stored, err := u.store.data(ctx, others)
	if err != nil {
		return nil, err
	}
	for _, version := range others {
		same, err := hasState(stored[version.ID], snapshots[version.RecordID].data)
		if err != nil {
			return nil, err
		}
		if !same {
			records = append(records, version.RecordID)
		}
	}

	return records, nil
}

// hasState reports whether a version has the values of the record. Fields that the schema has
// lost since then do not count, and new ones only if they have a value.
func hasState(version string, current []byte) (bool, error) {
	if version == "" {
		return false, nil // it was too large
	}
	stored, err := decode([]byte(version))
	if err != nil {
		return false, err
	}
	values, err := decode(current)
	if err != nil {
		return false, err
	}
	for key, value := range values {
		former, ok := stored[key]
		if links, isList := value.([]any); !ok && (value == nil || isList && len(links) == 0) {
			continue
		}
		if !ok || !reflect.DeepEqual(former, value) {
			return false, nil
		}
	}

	return true, nil
}

// record stores the records as they are after the statement.
func (u *update) record(ctx context.Context, ids []any) error {
	action := fs.ContentVersionUpdate
	if u.request != nil && u.request.RestoredFrom > 0 {
		action = fs.ContentVersionRestore
	}

	old, unused, keep := []string{}, []*fs.ContentVersion{}, u.vs.keep(u.schema)
	for group, done := range inGroups(ids, u.newest) {
		snapshots, size, err := u.reader.snapshots(ctx, group)
		if err != nil {
			return err
		}
		done(size)

		versions := make([]*fs.ContentVersion, 0, len(group))
		for _, id := range group {
			record := RecordKey(id)
			before, after := u.before[record], snapshots[record]
			if before == nil || after == nil {
				continue // a trigger or a hook has removed it
			}
			notStored := u.reader.changes(before, &after.snapshotState)
			if action == fs.ContentVersionUpdate && before.hash == after.hash && len(notStored) == 0 {
				if baseline := u.baselines[record]; baseline != nil {
					unused = append(unused, baseline.version)
					u.newest[record] = baseline.previous
				}
				continue
			}
			previous, version := u.newest[record], u.next(record, after, action)
			version.SameData = action == fs.ContentVersionUpdate && before.hash == after.hash
			replaces := version.SameData && previous.SameData && previous.Hash == version.Hash
			if replaces {
				if notStored, err = withNames(notStored, previous.NotStored); err != nil {
					return err
				}
				unused = append(unused, previous)
			}
			if len(notStored) > 0 {
				names, err := encode(notStored)
				if err != nil {
					return err
				}
				version.NotStored = string(names)
			}
			if version.Number > keep && !replaces {
				old = append(old, record)
			}
			versions = append(versions, version)
		}
		if err := u.insert(ctx, versions); err != nil {
			return err
		}
	}
	if _, err := u.store.removeVersions(ctx, unused); err != nil {
		return err
	}
	if err := u.store.prune(ctx, u.table, old, keep); err != nil {
		return err
	}
	u.answer()

	return nil
}

// withNames adds the names of ContentVersion.NotStored to a list.
func withNames(names []string, stored string) ([]string, error) {
	more := []string{}
	if stored != "" {
		if err := json.Unmarshal([]byte(stored), &more); err != nil {
			return nil, err
		}
	}
	names = append(names, more...)
	slices.Sort(names)

	return slices.Compact(names), nil
}

// answer tells the request which version the record has now.
func (u *update) answer() {
	if u.request != nil {
		u.request.Number = numberOf(u.newest[u.request.RecordID])
	}
	if u.outer != nil {
		u.outer.Follow(u.former, numberOf(u.newest[u.outer.RecordID]))
	}
}

// next returns the next version of a record.
func (u *update) next(record string, s *snapshot, action string) *fs.ContentVersion {
	version := &fs.ContentVersion{
		ID: uuid.Must(uuid.NewV7()), Table: u.table, RecordID: record, Number: numberOf(u.newest[record]) + 1, Action: action,
		ActorID: u.actorID, ActorType: u.actorType, Size: int64(len(s.data)), Hash: s.hash, CreatedAt: &u.now,
	}
	if len(s.data) <= u.vs.config.MaxSize() {
		version.Data = string(s.data)
	}
	if u.request != nil && action == fs.ContentVersionRestore {
		version.RestoredFrom = u.request.RestoredFrom
	}

	return version
}

func (u *update) insert(ctx context.Context, versions []*fs.ContentVersion) error {
	for _, batch := range batches(versions) {
		if err := u.store.insert(ctx, batch); err != nil {
			return err
		}
	}
	for _, version := range versions {
		version.Data = ""
		u.newest[version.RecordID] = version
	}

	return nil
}

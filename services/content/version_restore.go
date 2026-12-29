package contentservice

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/contentversion"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
	versionservice "github.com/fastschema/fastschema/services/version"
)

// maxRestoreTries is how often a restore starts again after a change by someone else.
const maxRestoreTries = 3

// VersionRestored is the answer for a restore. Fields that already have the value of the
// version are in none of the lists.
type VersionRestored struct {
	Version  int64           `json:"version"` // the newest version of the record
	Restored []string        `json:"restored"`
	Skipped  []*SkippedField `json:"skipped"`
}

// restoreContext is a request to update the record with the values of a version. Setters,
// hooks and the rules of permissions see these values as the payload.
type restoreContext struct {
	fs.Context

	payload *entity.Entity
}

func (c *restoreContext) Payload() (*entity.Entity, error) { return c.payload, nil }
func (c *restoreContext) Body() ([]byte, error)            { return c.payload.MarshalJSON() }
func (c *restoreContext) Bind(out any) error               { return c.BodyParser(out) }

func (c *restoreContext) BodyParser(out any) error {
	body, err := c.Body()
	if err != nil {
		return err
	}

	return json.Unmarshal(body, out)
}

// Restore updates a record with the values of a version. It needs the permissions to read
// and to update the record too, and the update has all checks of a normal one.
func (cs *ContentService) Restore(c fs.Context, _ any) (*VersionRestored, error) {
	record, err := cs.versionedRecord(c)
	if err != nil {
		return nil, err
	}
	number, err := parseVersion(c.Arg("number"))
	if err != nil {
		return nil, err
	}
	dryRun, err := strconv.ParseBool(c.Arg("dry_run", "false"))
	if err != nil {
		return nil, errors.BadRequest("dry_run must be true or false")
	}
	base, err := baseVersion(c, true, record.schema)
	if err != nil {
		return nil, err
	}
	version, data, err := cs.versionData(c, record, number)
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, errVersionTooLarge(version)
	}
	fields, err := restoreFields(c, record, data)
	if err != nil {
		return nil, err
	}

	for try := 1; ; try++ {
		result, err := cs.restoreOnce(c, record, number, data, fields, base, dryRun)
		var status *errors.Error
		if err != nil && base == nil && try < maxRestoreTries && errors.As(err, &status) && status.Code == versionservice.CodeConflict {
			continue // the client did not ask for a certain state of the record
		}

		return result, err
	}
}

// restoreFields returns the names that the request asks for, or nil for all fields.
func restoreFields(c fs.Context, record *versionedRecord, data map[string]any) (map[string]bool, error) {
	names := c.Arg("fields", "")
	if names == "" {
		return nil, nil
	}

	fields := map[string]bool{}
	for name := range strings.SplitSeq(names, ",") {
		name = strings.TrimSpace(name)
		field := record.schema.Field(name)
		// A version has the column of a relation to a single record.
		if field != nil && field.Relation != nil && field.Relation.HasFKs() {
			name = field.Relation.SourceColumn
		}
		if _, ok := data[name]; !ok && field == nil {
			return nil, errors.BadRequest("The version has no field %q", name)
		}
		fields[name] = true
	}

	return fields, nil
}

func (cs *ContentService) restoreOnce(
	c fs.Context,
	record *versionedRecord,
	number int64,
	data map[string]any,
	fields map[string]bool,
	base *int64,
	dryRun bool,
) (*VersionRestored, error) {
	// It is read before the values. An older number leads to a conflict and not to a lost change.
	newest, err := cs.versions.Newest(c, record.schema, record.id)
	if err != nil {
		return nil, err
	}
	current := int64(0)
	if newest != nil {
		current = newest.Number
	}
	expected := current
	if base != nil {
		expected = *base
	}

	plan, err := cs.planRestore(c, record, data, fields)
	if err != nil {
		return nil, err
	}
	action := &restoreContext{Context: c, payload: plan.payload}
	if !relationaccess.CanWith(c, action, "api.content."+record.schema.Name+".update") {
		return nil, errors.Forbidden("Restoring a version needs the permission api.content.%s.update", record.schema.Name)
	}

	result := &VersionRestored{Version: current, Restored: plan.restored, Skipped: plan.skipped}
	if expected != current {
		return nil, versionservice.Conflict(newest)
	}
	if dryRun || len(plan.restored) == 0 {
		return result, nil
	}

	request := &contentversion.Request{
		Schema: record.schema.Name, RecordID: versionservice.RecordKey(record.id), Base: &expected, RestoredFrom: number,
	}
	contentversion.Set(c, request)
	if err := cs.updateRecord(action, record.model, record.id, plan.payload); err != nil {
		return nil, err
	}

	result.Version = request.Number
	setVersionHeader(c, result.Version)

	return result, cs.checkRestored(c, record, plan, result)
}

// checkRestored reports the fields that have another value now than in the version, because
// a setter or a hook has changed it.
func (cs *ContentService) checkRestored(c fs.Context, record *versionedRecord, plan *restorePlan, result *VersionRestored) error {
	stored, err := cs.versions.Current(c, record.schema, record.id)
	if err != nil {
		return queryError(err)
	}
	if stored == nil {
		return nil // it was deleted since
	}

	result.Restored = []string{}
	for _, name := range plan.restored {
		value, err := cs.storedValue(record.schema.Field(name), stored[name])
		if err != nil || !equalJSON(value, plan.values[name]) {
			result.Skipped = append(result.Skipped, &SkippedField{name, skippedChanged})
			continue
		}
		result.Restored = append(result.Restored, name)
	}

	return nil
}

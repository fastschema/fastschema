package contentservice

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/contentversion"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
	"github.com/fastschema/fastschema/schema"
	versionservice "github.com/fastschema/fastschema/services/version"
)

// HeaderContentVersion has the number of the newest version of a record.
const HeaderContentVersion = "X-Content-Version"

// UseVersions sets the service that keeps the history of the records.
func (cs *ContentService) UseVersions(versions *versionservice.VersionService) {
	cs.versions = versions
}

func (cs *ContentService) addVersionResources(content *fs.Resource) {
	id := fs.CreateArg(fs.TypeString, "The content ID")
	number := contentversion.NumberArg
	content.
		Add(fs.NewResource("versions", cs.Versions, &fs.Meta{
			Get:  "/:id/versions",
			Args: fs.Args{"id": id, "page": contentversion.PageArg, "limit": contentversion.LimitArg},
		})).
		Add(fs.NewResource("version", cs.Version, &fs.Meta{
			Get:  "/:id/versions/:number",
			Args: fs.Args{"id": id, "number": number, "compare": contentversion.CompareArg},
		})).
		Add(fs.NewResource("restore", cs.Restore, &fs.Meta{
			Post: "/:id/versions/:number/restore",
			Args: fs.Args{
				"id": id, "number": number, "base_version": contentversion.BaseArg,
				"dry_run": contentversion.DryRunArg, "fields": contentversion.FieldsArg,
			},
		})).
		Add(fs.NewResource("versions-delete", cs.DeleteVersions, &fs.Meta{
			Delete: "/:id/versions",
			Args:   fs.Args{"id": id},
		}))
}

// HasResource reports whether a resource of the content API is a permission for the schema.
// Only schemas with versions have the ones for versions.
func HasResource(s *schema.Schema, name string) bool {
	switch name {
	case "versions", "restore":
		return s.Versions != nil
	case "version", "versions-delete": // they need versions, or a root user
		return false
	default:
		return true
	}
}

func infoOf(c fs.Context, v *fs.ContentVersion) *contentversion.Info {
	info := &contentversion.Info{
		Number: v.Number, Action: v.Action, RestoredFrom: v.RestoredFrom, ActorID: v.ActorID, ActorType: v.ActorType, CreatedAt: v.CreatedAt,
	}
	if c.User().IsRoot() {
		info.Size = &v.Size
	}

	return info
}

// versionedRecord is a record that the caller can read.
type versionedRecord struct {
	model  db.Model
	schema *schema.Schema
	id     any
}

var errNoRecord = errors.CreateErrorFn(404)

// versionedModel returns the model of a schema with versions.
func (cs *ContentService) versionedModel(c fs.Context) (db.Model, error) {
	model, err := cs.model(c.Arg("schema"))
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}
	if !cs.hasVersions(model.Schema()) {
		return nil, errors.BadRequest("versions are not enabled for schema %s", model.Schema().Name)
	}

	return model, nil
}

func (cs *ContentService) hasVersions(s *schema.Schema) bool {
	return cs.versions != nil && s.Versions != nil
}

// versionedRecord returns the record of the URL. Whoever reads a version also needs to be
// able to read the record: its rule can allow only some of them.
func (cs *ContentService) versionedRecord(c fs.Context) (*versionedRecord, error) {
	model, err := cs.versionedModel(c)
	if err != nil {
		return nil, err
	}

	s := model.Schema()
	id, err := parseIDArg(s, c.Arg("id"))
	if err != nil || !relationaccess.Can(c, "api.content."+s.Name+".detail") {
		return nil, errNoRecord("The record does not exist")
	}
	if id, err = cs.versions.Key(c, s, id); err != nil {
		return nil, queryError(err)
	}
	// The hooks of the app can limit which records a user finds.
	if _, err := model.Query(db.EQ(s.PrimaryKeyName(), id)).First(c); db.IsNotFound(err) {
		return nil, errNoRecord("The record does not exist")
	} else if err != nil {
		return nil, queryError(err)
	}

	return &versionedRecord{model: model, schema: s, id: id}, nil
}

// Versions lists the versions of a record without their data, the newest first.
func (cs *ContentService) Versions(c fs.Context, _ any) (*contentversion.List, error) {
	record, err := cs.versionedRecord(c)
	if err != nil {
		return nil, err
	}
	page, limit, err := pageAndLimit(c)
	if err != nil {
		return nil, err
	}
	versions, total, err := cs.versions.List(c, record.schema, record.id, page, limit)
	if err != nil {
		return nil, err
	}

	items := make([]*contentversion.Info, 0, len(versions))
	for _, version := range versions {
		items = append(items, infoOf(c, version))
	}
	pages := NewPagination(total, limit, page, nil)

	return &contentversion.List{
		Total: pages.Total, PerPage: pages.PerPage, CurrentPage: pages.CurrentPage, LastPage: pages.LastPage, Items: items,
	}, nil
}

// Version returns a version with its data, or the difference to another one.
func (cs *ContentService) Version(c fs.Context, _ any) (any, error) {
	record, err := cs.versionedRecord(c)
	if err != nil {
		return nil, err
	}
	number, err := parseVersion(c.Arg("number"))
	if err != nil {
		return nil, err
	}
	version, data, _, err := cs.versionData(c, record, number)
	if err != nil {
		return nil, err
	}
	current, err := cs.currentView(c, record)
	if err != nil {
		return nil, err
	}

	if target := c.Arg("compare", ""); target != "" {
		return cs.compare(c, record, version, number, data, current, target)
	}
	result := &contentversion.Version{Info: infoOf(c, version)}
	if data == nil {
		return result, nil // too large to be stored
	}
	shown, err := cs.view(c, record, data, current.record)
	if err != nil {
		return nil, err
	}
	result.Data, result.Skipped = shown.without(current)

	return result, nil
}

// compare returns the changes from a version to another one or to the current state.
func (cs *ContentService) compare(
	c fs.Context,
	record *versionedRecord,
	version *fs.ContentVersion,
	first int64, // the number of the request, which can be the one of a version that was replaced
	data map[string]any,
	current *versionView,
	target string,
) (*contentversion.Changes, error) {
	if data == nil {
		return nil, errVersionTooLarge(c, version)
	}
	before, err := cs.view(c, record, data, current.record)
	if err != nil {
		return nil, err
	}
	after, last := current, int64(math.MaxInt64)
	if target != "current" {
		if last, err = parseVersion(target); err != nil {
			return nil, err
		}
		other, data, _, err := cs.versionData(c, record, last)
		if err != nil {
			return nil, err
		}
		if data == nil {
			return nil, errVersionTooLarge(c, other)
		}
		if after, err = cs.view(c, record, data, current.record); err != nil {
			return nil, err
		}
	}

	result := compareViews(record.schema, before, after, current)
	keys, err := cs.versions.NotStored(c, record.schema, record.id, min(first, last), max(first, last))
	if err != nil {
		return nil, err
	}
	result.NotStored = len(keys) > 0
	names := record.schema.VersionFields()
	for _, key := range keys {
		// The name of a relation that is a column is the one of the column here.
		if name := names[key]; name != "" && record.schema.Versions.Excludes(record.schema, name) && !current.hidden[name] {
			result.NotStoredFields = append(result.NotStoredFields, name)
		}
	}

	return result, nil
}

func errVersionTooLarge(c fs.Context, version *fs.ContentVersion) error {
	if !c.User().IsRoot() {
		return errors.UnprocessableEntity("Version %d has no data, because it was too large", version.Number)
	}

	return errors.UnprocessableEntity("Version %d has no data, because its %d bytes were over the limit", version.Number, version.Size)
}

// versionData returns a version and its values, which are nil if it was too large, and the names
// of the fields in it that the schema does not have anymore.
func (cs *ContentService) versionData(
	c fs.Context,
	record *versionedRecord,
	number int64,
) (version *fs.ContentVersion, data map[string]any, removed []string, err error) {
	version, err = cs.versions.Get(c, record.schema, record.id, number)
	if err != nil {
		return nil, nil, nil, err
	}
	if version == nil {
		return nil, nil, nil, errors.NotFound("The record has no version %d", number)
	}
	if version.Data == "" {
		return version, nil, nil, nil
	}
	data, removed, err = versionservice.Values(record.schema, version.Data)
	if err != nil {
		return nil, nil, nil, errors.InternalServerError().Wrap(err)
	}

	return version, data, removed, nil
}

// DeleteVersions deletes the history of a record except for the newest version.
func (cs *ContentService) DeleteVersions(c fs.Context, _ any) (*contentversion.Deleted, error) {
	if !c.User().IsRoot() {
		return nil, errors.Forbidden("Only root users can delete versions")
	}
	record, err := cs.versionedRecord(c)
	if err != nil {
		return nil, err
	}
	deleted, err := cs.versions.Clear(c, record.schema, record.id)
	if err != nil {
		return nil, err
	}

	return &contentversion.Deleted{Deleted: deleted}, nil
}

func parseVersion(value string) (int64, error) {
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil || number < 0 || number == math.MaxInt64 {
		return 0, errors.BadRequest("%q is not the number of a version", value)
	}

	return number, nil
}

// baseVersion returns the version that the client has changed, or nil if it does not say.
func baseVersion(c fs.Context, enabled bool, s *schema.Schema) (*int64, error) {
	if value, ok := c.Args()["base_version"]; ok {
		if !enabled {
			// Without an error, the client would believe that nothing is overwritten.
			return nil, errors.BadRequest("versions are not enabled for schema %s", s.Name)
		}
		number, err := parseVersion(value)
		return &number, err
	}

	// Other schemas have always ignored the header.
	match := strings.TrimSpace(c.Header("If-Match"))
	if !enabled || match == "" || match == "*" {
		return nil, nil
	}
	number, err := parseVersion(strings.Trim(strings.TrimPrefix(match, "W/"), `"`))

	return &number, err
}

// refuseBase is for requests that can change many records. Without an error, the client would
// believe that the version is compared.
func (cs *ContentService) refuseBase(c fs.Context, s *schema.Schema) error {
	base, err := baseVersion(c, cs.hasVersions(s), s)
	if err == nil && base != nil {
		return errors.BadRequest("The version of a record can only be compared if the request is about a single one")
	}

	return err
}

// expectVersion tells the recorder of the versions which one the client has changed. The data are
// the ones of the update, or nil for a delete. It returns nil if the schema has no versions.
func (cs *ContentService) expectVersion(c fs.Context, s *schema.Schema, id any, data *entity.Entity) (*contentversion.Request, error) {
	base, err := baseVersion(c, cs.hasVersions(s), s)
	if err != nil || !cs.hasVersions(s) {
		return nil, err
	}
	if id, err = cs.versions.Key(c, s, id); err != nil {
		return nil, queryError(err)
	}
	request := &contentversion.Request{Schema: s.Name, RecordID: versionservice.RecordKey(id), Data: data, Base: base}
	contentversion.Set(c, request)

	return request, nil
}

// newestVersion returns the number of the newest version for the header. It must be read
// before the record: an older number leads to a conflict, a newer one would hide it.
func (cs *ContentService) newestVersion(c fs.Context, s *schema.Schema, id any) (number int64, ok bool) {
	if !cs.hasVersions(s) {
		return 0, false
	}
	id, err := cs.versions.Key(c, s, id)
	if err != nil {
		return 0, false // the record cannot be read either
	}
	version, err := cs.versions.Newest(c, s, id)
	if err != nil {
		// The record can still be read, also before the migration that creates the table.
		c.Logger().Errorf("content: the version of a record of %s cannot be read: %v", s.Name, err)
		return 0, false
	}
	if version == nil {
		return 0, true
	}

	return version.Number, true
}

func setVersionHeader(c fs.Context, number int64) {
	c.Header(HeaderContentVersion, strconv.FormatInt(number, 10))
	const expose = "Access-Control-Expose-Headers"
	// The app can have headers of its own that a browser may read.
	if response, ok := c.(interface {
		AppendHeader(key string, values ...string)
	}); ok {
		response.AppendHeader(expose, HeaderContentVersion)
	} else {
		c.Header(expose, HeaderContentVersion)
	}
}

// updateError returns the answer for a failed update.
func (cs *ContentService) updateError(c fs.Context, s *schema.Schema, err error) error {
	if invalid := schema.AsValidationError(err); invalid != nil {
		return invalid
	}
	if answer := cs.versionError(c, s, err); answer != nil {
		return answer
	}
	if isValidationError(err) {
		return errors.BadRequest().Wrap(err)
	}

	return errors.InternalServerError().Wrap(err)
}

// versionError returns the answer for a write that failed because of the versions: a
// conflict, or a migration that is missing. It returns nil for other reasons.
func (cs *ContentService) versionError(c fs.Context, s *schema.Schema, err error) error {
	if !cs.hasVersions(s) {
		return nil
	}
	var status *errors.Error
	if errors.As(err, &status) && status.Status == 409 {
		return status
	}
	if !cs.versions.IsReady(c) {
		return cs.versions.Error(c, err)
	}

	return nil
}

func equalJSON(a, b any) bool {
	first, errFirst := json.Marshal(a)
	second, errSecond := json.Marshal(b)

	return errFirst == nil && errSecond == nil && bytes.Equal(first, second)
}

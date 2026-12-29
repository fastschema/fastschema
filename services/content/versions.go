package contentservice

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/contentversion"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
	"github.com/fastschema/fastschema/schema"
	versionservice "github.com/fastschema/fastschema/services/version"
	"github.com/google/uuid"
)

// HeaderContentVersion has the number of the newest version of a record.
const HeaderContentVersion = "X-Content-Version"

// UseVersions sets the service that keeps the history of the records.
func (cs *ContentService) UseVersions(versions *versionservice.VersionService) {
	cs.versions = versions
}

func (cs *ContentService) addVersionResources(content *fs.Resource) {
	id := fs.CreateArg(fs.TypeString, "The content ID")
	number := fs.CreateArg(fs.TypeInt64, "The number of the version")
	content.
		Add(fs.NewResource("versions", cs.Versions, &fs.Meta{
			Get:  "/:id/versions",
			Args: fs.Args{"id": id},
		})).
		Add(fs.NewResource("version", cs.Version, &fs.Meta{
			Get:  "/:id/versions/:number",
			Args: fs.Args{"id": id, "number": number},
		})).
		Add(fs.NewResource("restore", cs.Restore, &fs.Meta{
			Post: "/:id/versions/:number/restore",
			Args: fs.Args{"id": id, "number": number},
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

// VersionInfo is what the API tells about a version.
type VersionInfo struct {
	Number       int64      `json:"number"`
	Action       string     `json:"action"`
	Draft        bool       `json:"draft"`
	RestoredFrom int64      `json:"restored_from"`
	ActorID      *uuid.UUID `json:"actor_id"`
	ActorType    string     `json:"actor_type"`
	Size         int64      `json:"size"`
	CreatedAt    *time.Time `json:"created_at"`
}

func infoOf(v *fs.ContentVersion) *VersionInfo {
	return &VersionInfo{
		Number: v.Number, Action: v.Action, Draft: v.Draft, RestoredFrom: v.RestoredFrom,
		ActorID: v.ActorID, ActorType: v.ActorType, Size: v.Size, CreatedAt: v.CreatedAt,
	}
}

type VersionPagination struct {
	Total       uint           `json:"total"`
	PerPage     uint           `json:"per_page"`
	CurrentPage uint           `json:"current_page"`
	LastPage    uint           `json:"last_page"`
	Items       []*VersionInfo `json:"items"`
}

// SkippedField is a field of a version that is not shown or not restored.
type SkippedField struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// The reasons for a skipped field.
const (
	skippedRemoved      = "field_removed"   // the schema does not have it anymore, or by another name
	skippedNotInVersion = "not_in_version"  // it was added later, or the version did not store it
	skippedExcluded     = "excluded"        // versions do not store it anymore
	skippedHidden       = "hidden"          // the caller cannot see it
	skippedType         = "type_changed"    // the value does not fit the type of the field
	skippedInvalid      = "invalid"         // the field does not allow the value anymore
	skippedRelated      = "related_missing" // some or all of the related records are gone
	skippedChanged      = "changed"         // a setter or a hook has stored another value
)

type VersionData struct {
	*VersionInfo

	Data    map[string]any  `json:"data"`
	Skipped []*SkippedField `json:"skipped,omitempty"`
}

type VersionChange struct {
	Old any `json:"old"`
	New any `json:"new"`
}

type VersionChanges struct {
	Changes map[string]*VersionChange `json:"changes"`
	Changed []string                  `json:"changed"`
	Skipped []*SkippedField           `json:"skipped,omitempty"`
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
	// The hooks of the app can limit which records a user finds.
	if _, err := model.Query(db.EQ(s.PrimaryKeyName(), id)).First(c); db.IsNotFound(err) {
		return nil, errNoRecord("The record does not exist")
	} else if err != nil {
		return nil, queryError(err)
	}

	return &versionedRecord{model: model, schema: s, id: id}, nil
}

// Versions lists the versions of a record without their data, the newest first.
func (cs *ContentService) Versions(c fs.Context, _ any) (*VersionPagination, error) {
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

	items := make([]*VersionInfo, 0, len(versions))
	for _, version := range versions {
		items = append(items, infoOf(version))
	}
	pages := NewPagination(total, limit, page, nil)

	return &VersionPagination{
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
	version, data, err := cs.versionData(c, record, number)
	if err != nil {
		return nil, err
	}
	current, err := cs.currentView(c, record)
	if err != nil {
		return nil, err
	}

	target := c.Arg("compare", "")
	if target == "" {
		result := &VersionData{VersionInfo: infoOf(version)}
		if data == nil {
			return result, nil // too large to be stored, as the size tells
		}
		shown, err := cs.view(c, record, data)
		if err != nil {
			return nil, err
		}
		result.Data, result.Skipped = shown.without(current)

		return result, nil
	}

	if data == nil {
		return nil, errVersionTooLarge(version)
	}
	before, err := cs.view(c, record, data)
	if err != nil {
		return nil, err
	}
	after := current
	if target != "current" {
		if number, err = parseVersion(target); err != nil {
			return nil, err
		}
		other, data, err := cs.versionData(c, record, number)
		if err != nil {
			return nil, err
		}
		if data == nil {
			return nil, errVersionTooLarge(other)
		}
		if after, err = cs.view(c, record, data); err != nil {
			return nil, err
		}
	}

	return compareViews(record.schema, before, after, current), nil
}

func errVersionTooLarge(version *fs.ContentVersion) error {
	return errors.UnprocessableEntity("Version %d has no data, because its %d bytes were over the limit", version.Number, version.Size)
}

// versionData returns a version and its values, which are nil if it was too large.
func (cs *ContentService) versionData(c fs.Context, record *versionedRecord, number int64) (*fs.ContentVersion, map[string]any, error) {
	version, err := cs.versions.Get(c, record.schema, record.id, number)
	if err != nil {
		return nil, nil, err
	}
	if version == nil {
		return nil, nil, errors.NotFound("The record has no version %d", number)
	}
	if version.Data == "" {
		return version, nil, nil
	}
	data, err := versionservice.Decode(version.Data)
	if err != nil {
		return nil, nil, errors.InternalServerError().Wrap(err)
	}

	return version, data, nil
}

// DeleteVersions deletes the history of a record except for the newest version.
func (cs *ContentService) DeleteVersions(c fs.Context, _ any) (fs.Map, error) {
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

	return fs.Map{"deleted": deleted}, nil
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
	if value := c.Arg("base_version", ""); value != "" {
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

// expectVersion tells the recorder of the versions which one the client has changed. It
// returns nil if the schema has no versions.
func (cs *ContentService) expectVersion(c fs.Context, s *schema.Schema, id any) (*contentversion.Request, error) {
	base, err := baseVersion(c, cs.hasVersions(s), s)
	if err != nil || !cs.hasVersions(s) {
		return nil, err
	}
	request := &contentversion.Request{Schema: s.Name, RecordID: versionservice.RecordKey(id), Base: base}
	contentversion.Set(c, request)

	return request, nil
}

// newestVersion returns the number of the newest version for the header. It must be read
// before the record: an older number leads to a conflict, a newer one would hide it.
func (cs *ContentService) newestVersion(c fs.Context, s *schema.Schema, id any) (number int64, ok bool) {
	if !cs.hasVersions(s) {
		return 0, false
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
	c.Header("Access-Control-Expose-Headers", HeaderContentVersion)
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

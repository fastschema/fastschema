package contentservice

import (
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	fileservice "github.com/fastschema/fastschema/services/file"
	roleservice "github.com/fastschema/fastschema/services/role"
	"github.com/google/uuid"
)

// The permissions of the content API must not let a user become root or take
// over the account of a root user. The checks below apply to everyone else.
// Roles and permissions can still be delegated with the role service.

// checkRead checks if the user of the request may read the content of a schema.
func (cs *ContentService) checkRead(c fs.Context, s *schema.Schema) error {
	// Sessions hold the state of logins, one-time passwords and email tokens.
	if s.Name == "session" && !c.User().IsRoot() {
		return errors.Forbidden("Only root users can access sessions")
	}

	return nil
}

// maxRelationDepth is the number of names in the path of a selected field. Every
// relation in it multiplies the records to load, also if it leads back to the
// schema where it began.
const maxRelationDepth = 10

func checkRelationDepth(path string) error {
	if strings.Count(path, ".") >= maxRelationDepth {
		return errors.BadRequest("A selected field must not have more than %d levels", maxRelationDepth)
	}

	return nil
}

// checkRelations checks if the user may read the related records that a request
// selects or uses in a filter.
func checkRelations(
	access *relationaccess.Checker,
	s *schema.Schema,
	columns []string,
	options db.RelationOptions,
	predicates []*db.Predicate,
) error {
	for _, column := range columns {
		if err := checkRelationDepth(column); err != nil {
			return err
		}
	}

	for path, option := range options {
		if err := checkRelationDepth(path); err != nil {
			return err
		}

		if option == nil {
			continue
		}

		for _, column := range option.Select {
			if err := checkRelationDepth(path + "." + column); err != nil {
				return err
			}
		}
	}

	if err := access.Fields(s, columns...); err != nil {
		return err
	}

	if err := access.Options(s, options); err != nil {
		return err
	}

	return access.Predicates(s, predicates...)
}

// IsRootOnly reports whether only root users may change the content of a schema.
func IsRootOnly(schemaName string) bool {
	return schemaName == "role" || schemaName == "permission" || schemaName == "session"
}

// checkWrite checks if the user of the request may create, update or delete the
// content of a schema. The data is nil for a delete.
func (cs *ContentService) checkWrite(c fs.Context, s *schema.Schema, data *entity.Entity) error {
	if c.User().IsRoot() {
		return nil
	}

	if IsRootOnly(s.Name) {
		return errors.Forbidden("Only root users can change the content of %s", s.Name)
	}

	switch s.Name {
	case "user":
		if changesField(data, "roles") {
			return errors.Forbidden("Only root users can change role assignments")
		}
		if changesField(data, "files") {
			return errors.Forbidden("Only root users can change the owner of a file")
		}
	default:
		if s.IsJunctionSchema && s.Name == cs.roleJunctionName() {
			return errors.Forbidden("Only root users can change role assignments")
		}
	}

	return nil
}

// checkUpdate is checkWrite for the existing content that matches the predicates.
func (cs *ContentService) checkUpdate(
	c fs.Context,
	model db.Model,
	data *entity.Entity,
	predicates ...*db.Predicate,
) error {
	if err := cs.checkWrite(c, model.Schema(), data); err != nil {
		return err
	}
	if err := checkDefaultRoles(c, model, data, predicates...); err != nil {
		return err
	}

	if c.User().IsRoot() {
		return nil
	}

	// The owner may delete a file, and its content is what the disk and the path say.
	if model.Schema().Name == "file" {
		for _, name := range []string{"owner", "owner_id", "disk", "path"} {
			if changesField(data, name) {
				return errors.Forbidden("Only root users can change the %s of a file", name)
			}
		}
	}

	if model.Schema().Name != "user" {
		return nil
	}

	predicates = append([]*db.Predicate{db.EQ("roles.root", true)}, predicates...)
	rootUsers, err := model.Query(predicates...).Count(c, &db.QueryOption{})
	if err != nil {
		return errors.InternalServerError().Wrap(err)
	}

	if rootUsers > 0 {
		return errors.Forbidden("Only root users can change root users")
	}

	return nil
}

// checkDefaultRoles refuses to set the time of deletion of a default role, which would
// delete it, and to take its flags.
func checkDefaultRoles(c fs.Context, model db.Model, data *entity.Entity, predicates ...*db.Predicate) error {
	if model.Schema().Name != "role" {
		return nil
	}

	withFlag := func(flag string) ([]string, error) {
		defaultRoles := append([]*db.Predicate{db.EQ("system", true), db.EQ(flag, true)}, predicates...)
		roles, err := model.Query(defaultRoles...).Select("name").Get(c)
		if err != nil {
			return nil, errors.InternalServerError().Wrap(err)
		}
		return utils.Map(roles, func(role *entity.Entity) string { return role.GetString("name") }), nil
	}

	if changesField(data, entity.FieldDeletedAt) {
		names, err := withFlag("system")
		if err != nil {
			return err
		}
		if err := roleservice.CheckDelete(len(names) > 0); err != nil {
			return err
		}
	}

	return roleservice.CheckFlags(data, withFlag)
}

// checkCreate is checkWrite for a new record. A record for a file that is already
// stored would let its owner delete the file.
func (cs *ContentService) checkCreate(c fs.Context, s *schema.Schema, data *entity.Entity) error {
	if err := cs.checkWrite(c, s, data); err != nil {
		return err
	}

	if s.Name == "file" && !c.User().IsRoot() && !fileservice.IsAbsoluteURL(data.GetString("path")) {
		return errors.Forbidden("Only root users can create records for stored files. Upload the file instead")
	}

	return nil
}

// checkDelete checks if the user of the request may delete the records, which has
// the same limits as the file service and the role service.
func (cs *ContentService) checkDelete(c fs.Context, s *schema.Schema, records ...*entity.Entity) error {
	if s.Name == "role" {
		for _, record := range records {
			system, _ := record.Get("system").(bool)
			if err := roleservice.CheckDelete(system); err != nil {
				return err
			}
		}
	}

	user := c.User()
	if s.Name != "file" || user.IsRoot() {
		return nil
	}

	for _, record := range records {
		ownerID, _ := record.Get("owner_id").(uuid.UUID)
		if user == nil || user.ID == uuid.Nil || ownerID != user.ID {
			return errors.Forbidden("Only the owner can delete a file")
		}
	}

	return nil
}

// changesField reports whether the data of a create or an update changes a field.
func changesField(data *entity.Entity, name string) bool {
	if data == nil {
		return false
	}

	// Setting a relation to null (or to an empty array, which is decoded as
	// null) changes nothing.
	if data.Get(name) != nil {
		return true
	}

	for _, block := range []string{"$set", "$add", "$clear"} {
		if fields, ok := data.Get(block).(*entity.Entity); ok {
			if value, exists := fields.Data().Get(name); exists && (value != nil || block == "$clear") {
				return true
			}
		}
	}

	return false
}

// roleJunctionName returns the name of the junction schema between users and roles.
func (cs *ContentService) roleJunctionName() string {
	userSchema, err := cs.DB().SchemaBuilder().Schema("user")
	if err != nil {
		return ""
	}

	if roles := userSchema.Field("roles"); roles != nil && roles.Relation != nil {
		return roles.Relation.JunctionTable
	}

	return ""
}

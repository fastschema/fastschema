package contentservice

import (
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
	"github.com/fastschema/fastschema/schema"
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

// checkWrite checks if the user of the request may create, update or delete the
// content of a schema. The data is nil for a delete.
func (cs *ContentService) checkWrite(c fs.Context, s *schema.Schema, data *entity.Entity) error {
	if c.User().IsRoot() {
		return nil
	}

	switch s.Name {
	case "role", "permission", "session":
		return errors.Forbidden("Only root users can change the content of %s", s.Name)
	case "user":
		if changesField(data, "roles") {
			return errors.Forbidden("Only root users can change role assignments")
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

	if model.Schema().Name != "user" || c.User().IsRoot() {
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

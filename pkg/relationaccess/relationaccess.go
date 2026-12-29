// Package relationaccess checks the permissions of requests that read related
// records. A request is authorized for the schema in its URL only, but selected
// fields and filters can lead to other schemas.
package relationaccess

import (
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/hiddenschema"
	"github.com/fastschema/fastschema/schema"
)

const localPermissionCheck = "permission_check"

// SetPermissionCheck stores the function that tells if the user of the request
// has the permission for a resource. The middleware that authorizes requests
// calls it. Without it, the application has no permissions to check.
func SetPermissionCheck(c fs.Context, can func(resourceID string) bool) {
	c.Local(localPermissionCheck, can)
}

// Can reports whether the user of the request has the permission for a resource.
func Can(c fs.Context, resourceID string) bool {
	if c.User().IsRoot() {
		return true
	}

	can, ok := c.Local(localPermissionCheck).(func(string) bool)

	return !ok || can(resourceID)
}

const localPermissionCheckFor = "permission_check_for"

// SetPermissionCheckFor stores the function that checks the rules of a permission with
// another context than the one of the request.
func SetPermissionCheckFor(c fs.Context, can func(c fs.Context, resourceID string) bool) {
	c.Local(localPermissionCheckFor, can)
}

// CanWith is Can for something that the request leads to, and that has another payload. The
// rules of the permission see the context of this instead of the one of the request.
func CanWith(c, action fs.Context, resourceID string) bool {
	if c.User().IsRoot() {
		return true
	}
	if can, ok := c.Local(localPermissionCheckFor).(func(fs.Context, string) bool); ok {
		return can(action, resourceID)
	}

	return Can(c, resourceID)
}

const localReauthorize = "reauthorize"

// SetReauthorize stores the function that authorizes the request again, with the
// current state of the login, the user and the roles. Connections that stay open
// after their request, such as websockets, need it.
func SetReauthorize(c fs.Context, reauthorize func() error) {
	c.Local(localReauthorize, reauthorize)
}

// Reauthorize returns an error if the user of the request is not allowed to send
// it anymore. The permission check of the request is up to date after that.
func Reauthorize(c fs.Context) error {
	if reauthorize, ok := c.Local(localReauthorize).(func() error); ok {
		return reauthorize()
	}

	return nil
}

// Checker checks one request.
type Checker struct {
	c       fs.Context
	builder *schema.Builder
	allowed map[string]bool // by schema
}

func New(c fs.Context, builder *schema.Builder) *Checker {
	return &Checker{c: c, builder: builder, allowed: map[string]bool{}}
}

// CanRead reports whether the user may read records of the schema through a
// relation. That takes the permission to list them or to read a single one.
func (ch *Checker) CanRead(schemaName string) bool {
	if hiddenschema.Is(schemaName) {
		return false
	}

	if ch.c.User().IsRoot() {
		return true
	}

	// Sessions hold the state of logins, one-time passwords and email tokens.
	if schemaName == "session" {
		return false
	}

	can, ok := ch.c.Local(localPermissionCheck).(func(string) bool)
	if !ok {
		return true
	}

	allowed, checked := ch.allowed[schemaName]
	if !checked {
		allowed = can("api.content."+schemaName+".list") || can("api.content."+schemaName+".detail")
		ch.allowed[schemaName] = allowed
	}

	return allowed
}

// Fields checks selected fields such as "title", "author" and "author.email".
func (ch *Checker) Fields(s *schema.Schema, fields ...string) error {
	for _, field := range fields {
		if _, err := ch.follow(s, field); err != nil {
			return err
		}
	}

	return nil
}

// Predicates checks the fields of a filter. Comparing the key of a related record
// reads nothing of it, so only the relations before the last field count.
func (ch *Checker) Predicates(s *schema.Schema, predicates ...*db.Predicate) error {
	for _, predicate := range predicates {
		target, name := s, predicate.Field
		if end := strings.LastIndex(name, "."); end > 0 {
			var err error
			if target, err = ch.follow(s, name[:end]); err != nil {
				return err
			}
			name = name[end+1:]
		}

		if err := checkComparable(target, name); err != nil {
			return err
		}

		if err := ch.Predicates(s, predicate.And...); err != nil {
			return err
		}

		if err := ch.Predicates(s, predicate.Or...); err != nil {
			return err
		}
	}

	return nil
}

// Order checks the fields that records are sorted by, such as "-created_at".
func (ch *Checker) Order(s *schema.Schema, order string) error {
	for field := range strings.SplitSeq(order, ",") {
		if err := checkComparable(s, strings.TrimPrefix(strings.TrimSpace(field), "-")); err != nil {
			return err
		}
	}

	return nil
}

// checkComparable refuses to compare passwords. They are never returned, but the
// result of a filter or the order of the records would tell something about them.
func checkComparable(s *schema.Schema, field string) error {
	if s != nil && s.Name == "user" && field == "password" {
		return errors.BadRequest("Users cannot be filtered or sorted by password")
	}

	return nil
}

// Options checks the options for loading relations.
func (ch *Checker) Options(s *schema.Schema, options db.RelationOptions) error {
	for path, option := range options {
		target, err := ch.follow(s, path)
		if err != nil {
			return err
		}

		if target == nil || option == nil {
			continue // Loading it fails, or there is nothing to load.
		}

		if err := ch.Fields(target, option.Select...); err != nil {
			return err
		}

		if err := ch.Order(target, option.Sort); err != nil {
			return err
		}

		predicates, err := db.CreatePredicatesFromRelationFilter(ch.builder, target, option.Filter)
		if err != nil {
			return errors.BadRequest(err.Error())
		}

		if err := ch.Predicates(target, predicates...); err != nil {
			return err
		}
	}

	return nil
}

// follow checks every relation of a path. It returns the schema that the path
// leads to, or nil if it does not only consist of relations. It reads the path
// like the query does: the first dot separates the relation from the rest.
func (ch *Checker) follow(s *schema.Schema, path string) (*schema.Schema, error) {
	for path != "" {
		name, rest, _ := strings.Cut(path, ".")
		field := s.Field(name)
		if field == nil || !field.Type.IsRelationType() || field.Relation == nil {
			return nil, nil
		}

		if target := field.Relation.TargetSchemaName; !ch.CanRead(target) {
			return nil, errors.Forbidden(
				"Reading %s.%s needs the permission api.content.%s.list or api.content.%s.detail",
				s.Name, name, target, target,
			)
		}

		target, err := ch.builder.Schema(field.Relation.TargetSchemaName)
		if err != nil {
			return nil, errors.BadRequest(err.Error())
		}

		s, path = target, rest
	}

	return s, nil
}

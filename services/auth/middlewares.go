package authservice

import (
	"fmt"
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auditlog"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/golang-jwt/jwt/v4"
	"github.com/google/uuid"
)

func (as *AuthService) ParseUser(c fs.Context) error {
	authToken := c.AuthToken()
	jwtToken, err := jwt.ParseWithClaims(
		authToken,
		&fs.UserJwtClaims{},
		func(token *jwt.Token) (any, error) {
			return []byte(as.AppKey()), nil
		},
	)

	if err == nil {
		// Refresh tokens have the same signature, but no user.
		if claims, ok := jwtToken.Claims.(*fs.UserJwtClaims); ok && jwtToken.Valid && claims.User != nil {
			check, err := as.checkToken(c, claims)
			if err != nil {
				c.Logger().Errorf("failed to check access token: %v", err)
				return errors.InternalServerError("failed to check access token")
			}

			switch check.state {
			case tokenValid:
				user := claims.User
				user.Active = true
				user.RoleIDs = check.currentRoles(user.RoleIDs)
				user.Roles = as.GetRolesFromIDs(user.RoleIDs)
				c.Local("user", user)
				if claims.SessionID != nil {
					c.Local(localSessionID, *claims.SessionID)
				}
			case tokenUserInactive:
				c.Local(localUserInactive, true)
			}
		}
	}

	// Capture the request actor (user/guest + IP/method/path/trace) so the DB
	// hooks can attribute audit-trail entries. Runs for every request since
	// ParseUser is a global middleware.
	auditlog.WithActor(c, auditlog.ActorFromRequest(c))

	return c.Next()
}

func (as *AuthService) Authorize(c fs.Context) error {
	resource := c.Resource()
	if resource == nil {
		return errors.NotFound("Resource not found")
	}

	resourceID := resource.ID()

	// If the resource id has prefix with "content.", for example: content.create
	// Then add the schema name to the id: content.category.create
	// Do this to clarify the content schema because the content service is dynamic.
	if strings.HasPrefix(resourceID, "api.content.") {
		resourceID = fmt.Sprintf("api.content.%s.%s", c.Arg("schema"), resourceID[12:])
	}

	// If the resource id is "api.realtime.content"
	// Then add the schema name and event name to the id: api.realtime.content.category.create
	if resourceID == "api.realtime.content" {
		resourceID = fmt.Sprintf("api.realtime.content.%s.%s", c.Arg("schema"), c.Arg("event", "*"))
	}

	var emptyUUID uuid.UUID
	user := c.User()
	if user == nil {
		guestRoles := as.RolesByName(fs.RoleGuest.Name)
		if len(guestRoles) == 0 {
			c.Logger().Errorf("guest role '%s' not found in cache; anonymous request has no permissions", fs.RoleGuest.Name)
		}
		user = &fs.User{
			ID:       emptyUUID,
			Username: "",
			Roles:    guestRoles,
		}
	}

	// Allow root user to access all routes.
	if user.IsRoot() {
		return nil
	}

	relationaccess.SetPermissionCheck(c, func(resourceID string) bool {
		return as.AuthUserCan(c, user, resourceID)
	})

	// Allow white listed routes.
	if resource.IsPublic() {
		return nil
	}

	// Disallow inactive users.
	if c.Local(localUserInactive) == true || (user.ID != emptyUUID && !user.Active) {
		return errors.Forbidden("User is inactive")
	}

	if as.AuthUserCan(c, user, resourceID) {
		return nil
	}

	return utils.If(
		user.ID != emptyUUID,
		errors.Forbidden("Forbidden"),
		errors.Unauthorized("Unauthorized"),
	)
}

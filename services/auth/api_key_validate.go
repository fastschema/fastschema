package authservice

import (
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
)

const (
	defaultAPIKeyLifetime = 90 // days
	maxAPIKeyNameLength   = 100
	maxAPIKeyRoles        = 50
)

// validateAPIKey returns the data of a new key that the client may choose.
func (as *AuthService) validateAPIKey(c fs.Context, input *APIKeyCreate, now time.Time) (*fs.APIKey, error) {
	if input == nil {
		return nil, errors.UnprocessableEntity("The name and the roles of the API key are required")
	}

	name := strings.TrimSpace(input.Name)
	if name == "" || utf8.RuneCountInString(name) > maxAPIKeyNameLength || strings.ContainsFunc(name, unicode.IsControl) {
		return nil, errors.UnprocessableEntity(
			"The name of an API key must have 1 to %d characters in one line", maxAPIKeyNameLength,
		)
	}

	roleIDs := []uuid.UUID{}
	for _, id := range input.RoleIDs {
		if !slices.Contains(roleIDs, id) {
			roleIDs = append(roleIDs, id)
		}
	}
	if err := as.checkAPIKeyRoles(c, roleIDs); err != nil {
		return nil, err
	}

	expiresAt, err := as.apiKeyExpiry(input.ExpiresAt, now)
	if err != nil {
		return nil, err
	}

	return &fs.APIKey{
		Name:      name,
		RoleIDs:   utils.Map(roleIDs, func(id uuid.UUID) string { return id.String() }),
		ExpiresAt: &expiresAt,
	}, nil
}

// checkAPIKeyRoles reads the roles from the database. The cache of the roles can be
// older than a role that has just become a root role on another instance.
func (as *AuthService) checkAPIKeyRoles(c fs.Context, ids []uuid.UUID) error {
	if len(ids) == 0 || len(ids) > maxAPIKeyRoles {
		return errors.UnprocessableEntity("An API key must have 1 to %d roles", maxAPIKeyRoles)
	}

	roles, err := db.Builder[*fs.Role](as.DB()).
		Where(db.In("id", utils.Map(ids, func(id uuid.UUID) any { return id }))).
		Select("id", "name", "root").
		Get(c)
	if err != nil {
		return errors.InternalServerError().Wrap(err)
	}
	if len(roles) != len(ids) {
		return errors.UnprocessableEntity("A role of the API key does not exist")
	}

	for _, role := range roles {
		if role.Root {
			return errors.UnprocessableEntity("An API key cannot have the root role '%s'", role.Name)
		}
	}

	return nil
}

func (as *AuthService) apiKeyExpiry(requested *time.Time, now time.Time) (time.Time, error) {
	maxLifetime := as.apiKeyConfig().GetMaxLifetime()
	latest := now.AddDate(0, 0, maxLifetime)
	if requested == nil {
		return now.AddDate(0, 0, min(defaultAPIKeyLifetime, maxLifetime)), nil
	}

	expiresAt := requested.UTC().Truncate(time.Second)
	if !expiresAt.After(now) {
		return time.Time{}, errors.UnprocessableEntity("The API key must expire in the future")
	}

	// Clients send the end of a day, or have a clock that is not exact.
	if expiresAt.After(latest.AddDate(0, 0, 1)) {
		return time.Time{}, errors.UnprocessableEntity("The API key must expire within %d days", maxLifetime)
	}
	if expiresAt.After(latest) {
		expiresAt = latest
	}

	return expiresAt, nil
}

package authservice

import (
	"math"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/apikey"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
)

const (
	apiKeyDefaultLimit = 20
	apiKeyMaxLimit     = 100
	// All usable keys are kept in memory.
	maxAPIKeys = 10_000
)

// The status of an API key.
const (
	APIKeyStatusActive  = "active"
	APIKeyStatusExpired = "expired"
	APIKeyStatusRevoked = "revoked"
)

// APIKeyRole is a role of an API key. A root role does not count for the key.
type APIKeyRole struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	Root bool      `json:"root"`
}

// APIKeyCreator is the user who created an API key.
type APIKeyCreator struct {
	ID       uuid.UUID `json:"id"`
	Username string    `json:"username"`
}

// APIKeyInfo describes an API key.
type APIKeyInfo struct {
	ID         uuid.UUID      `json:"id"`
	Name       string         `json:"name"`
	KeyID      string         `json:"key_id"` // the part of the key that is not secret
	Status     string         `json:"status"` // active, expired or revoked
	RoleIDs    []string       `json:"role_ids"`
	Roles      []*APIKeyRole  `json:"roles"` // without deleted roles
	CreatedBy  uuid.UUID      `json:"created_by"`
	Creator    *APIKeyCreator `json:"creator"` // null if the account was deleted
	CreatedAt  *time.Time     `json:"created_at"`
	ExpiresAt  *time.Time     `json:"expires_at"`
	RevokedAt  *time.Time     `json:"revoked_at"`
	LastUsedAt *time.Time     `json:"last_used_at"`
	LastUsedIP string         `json:"last_used_ip"`

	// Key is the key itself. Only the answer of a create has it.
	Key string `json:"key,omitempty"`
}

// APIKeyList is a page of API keys, the newest first.
type APIKeyList struct {
	Total       int           `json:"total"`
	PerPage     int           `json:"per_page"`
	CurrentPage int           `json:"current_page"`
	LastPage    int           `json:"last_page"`
	MaxLifetime int           `json:"max_lifetime"` // of new keys, in days
	Items       []*APIKeyInfo `json:"items"`
}

// APIKeyCreate is the request to create an API key.
type APIKeyCreate struct {
	Name      string      `json:"name"`
	RoleIDs   []uuid.UUID `json:"role_ids"`
	ExpiresAt *time.Time  `json:"expires_at"` // default: in 90 days
}

// CreateAPIKeyResource adds the routes to manage API keys. Every handler checks that
// a root user sends the request, because permissions could be given to other roles.
func (as *AuthService) CreateAPIKeyResource(api *fs.Resource) {
	api.Group("api-key").
		Add(fs.NewResource("list", as.ListAPIKeys, &fs.Meta{
			Get: "/",
			Args: fs.Args{
				"page":  {Type: fs.TypeUint, Description: "The page number"},
				"limit": {Type: fs.TypeUint, Description: "The number of keys per page, at most 100"},
			},
		})).
		Add(fs.NewResource("create", as.CreateAPIKey, &fs.Meta{Post: "/"})).
		Add(fs.NewResource("revoke", as.RevokeAPIKey, &fs.Meta{
			Delete: "/:id",
			Args:   fs.Args{"id": fs.CreateArg(fs.TypeUUID, "The ID of the API key")},
		}))
}

func (as *AuthService) checkManagesAPIKeys(c fs.Context) error {
	if as.apiKeyConfig().IsDisabled() {
		return errors.Forbidden("API keys are disabled")
	}

	user := c.User()
	if user == nil {
		return errors.Unauthorized("Only root users can manage API keys")
	}
	if user.IsAPIKey() || !user.IsRoot() {
		return errors.Forbidden("Only root users can manage API keys")
	}

	return nil
}

// ListAPIKeys returns the API keys. Revoked and expired ones stay in the list.
func (as *AuthService) ListAPIKeys(c fs.Context, _ any) (*APIKeyList, error) {
	if err := as.checkManagesAPIKeys(c); err != nil {
		return nil, err
	}

	total, err := db.Builder[*fs.APIKey](as.DB()).Count(c)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}

	limit := c.ArgInt("limit", apiKeyDefaultLimit)
	if limit < 1 {
		limit = apiKeyDefaultLimit
	}
	limit = min(limit, apiKeyMaxLimit)
	lastPage := int(math.Ceil(float64(total) / float64(limit)))
	page := max(c.ArgInt("page", 1), 1)

	keys := []*fs.APIKey{}
	if page <= lastPage {
		// The IDs are sorted by the time of the creation.
		keys, err = db.Builder[*fs.APIKey](as.DB()).
			Order("-id").
			Limit(uint(limit)).
			Offset(uint((page - 1) * limit)).
			Get(c)
		if err != nil {
			return nil, errors.InternalServerError().Wrap(err)
		}
	}

	items, err := as.describeAPIKeys(c, keys...)
	if err != nil {
		return nil, err
	}

	return &APIKeyList{
		Total:       total,
		PerPage:     limit,
		CurrentPage: page,
		LastPage:    lastPage,
		MaxLifetime: as.apiKeyConfig().GetMaxLifetime(),
		Items:       items,
	}, nil
}

// CreateAPIKey creates an API key. Its answer is the only one with the key itself.
func (as *AuthService) CreateAPIKey(c fs.Context, input *APIKeyCreate) (*APIKeyInfo, error) {
	if err := as.checkManagesAPIKeys(c); err != nil {
		return nil, err
	}

	now := time.Now().UTC().Truncate(time.Second)
	data, err := as.validateAPIKey(c, input, now)
	if err != nil {
		return nil, err
	}

	usable, err := db.Builder[*fs.APIKey](as.DB()).
		Where(db.Null("revoked_at", true), db.GT("expires_at", now)).
		Count(c)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	if usable >= maxAPIKeys {
		return nil, errors.UnprocessableEntity("There are already %d API keys. Revoke those that are not needed", usable)
	}

	text, key := apikey.New()
	data.KeyID, data.KeyHash = key.ID, key.Hash
	data.CreatedBy, data.CreatedAt = c.User().ID, &now
	created, err := db.Create[*fs.APIKey](c, as.DB(), entity.New().
		Set("name", data.Name).
		Set("key_id", data.KeyID).
		Set("key_hash", data.KeyHash).
		Set("role_ids", data.RoleIDs).
		Set("created_by", data.CreatedBy).
		Set("created_at", now).
		Set("expires_at", *data.ExpiresAt))
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	data.ID = created.ID
	as.forgetAPIKeys(data.ID)

	items, err := as.describeAPIKeys(c, data)
	if err != nil {
		return nil, err
	}

	c.Header("Cache-Control", "no-store")
	items[0].Key = text

	return items[0], nil
}

// RevokeAPIKey ends an API key for good. The record stays, because the audit log
// refers to it.
func (as *AuthService) RevokeAPIKey(c fs.Context, _ any) (*APIKeyInfo, error) {
	if err := as.checkManagesAPIKeys(c); err != nil {
		return nil, err
	}

	id, err := uuid.Parse(c.Arg("id"))
	if err != nil {
		return nil, errors.BadRequest("Invalid ID of an API key")
	}

	// A key that is already revoked keeps its time.
	if _, err := db.Update[*fs.APIKey](c, as.DB(),
		entity.New().Set("revoked_at", time.Now().UTC().Truncate(time.Second)),
		[]*db.Predicate{db.EQ("id", id), db.Null("revoked_at", true)},
	); err != nil && !db.IsNotFound(err) {
		return nil, errors.InternalServerError().Wrap(err)
	}

	key, err := db.Builder[*fs.APIKey](as.DB()).Where(db.EQ("id", id)).Only(c)
	if db.IsNotFound(err) {
		return nil, errors.NotFound("API key not found")
	}
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}

	items, err := as.describeAPIKeys(c, key)
	if err != nil {
		return nil, err
	}

	return items[0], nil
}

// describeAPIKeys adds the names of the roles and of the creators.
func (as *AuthService) describeAPIKeys(c fs.Context, keys ...*fs.APIKey) ([]*APIKeyInfo, error) {
	creators := map[uuid.UUID]*APIKeyCreator{}
	if len(keys) > 0 {
		users, err := db.Builder[*fs.User](as.DB()).
			Where(db.In("id", utils.Unique(utils.Map(keys, func(key *fs.APIKey) any { return key.CreatedBy })))).
			Select("id", "username").
			Get(c)
		if err != nil {
			return nil, errors.InternalServerError().Wrap(err)
		}
		for _, user := range users {
			creators[user.ID] = &APIKeyCreator{ID: user.ID, Username: user.Username}
		}
	}

	return utils.Map(keys, func(key *fs.APIKey) *APIKeyInfo {
		roles := as.GetRolesFromIDs(parseRoleIDs(key.RoleIDs))
		return &APIKeyInfo{
			ID:      key.ID,
			Name:    key.Name,
			KeyID:   key.KeyID,
			Status:  apiKeyStatus(key),
			RoleIDs: append([]string{}, key.RoleIDs...),
			Roles: utils.Map(roles, func(role *fs.Role) *APIKeyRole {
				return &APIKeyRole{ID: role.ID, Name: role.Name, Root: role.Root}
			}),
			CreatedBy:  key.CreatedBy,
			Creator:    creators[key.CreatedBy],
			CreatedAt:  key.CreatedAt,
			ExpiresAt:  key.ExpiresAt,
			RevokedAt:  key.RevokedAt,
			LastUsedAt: key.LastUsedAt,
			LastUsedIP: key.LastUsedIP,
		}
	}), nil
}

func apiKeyStatus(key *fs.APIKey) string {
	switch {
	case key.RevokedAt != nil:
		return APIKeyStatusRevoked
	case key.ExpiresAt == nil || !time.Now().Before(*key.ExpiresAt):
		return APIKeyStatusExpired
	default:
		return APIKeyStatusActive
	}
}

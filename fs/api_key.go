package fs

import (
	"time"

	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

const (
	// APIKeySchema is the name of the schema of APIKey, and APIKeyTable its table.
	// They are not available in the content API, for anyone.
	APIKeySchema = "_api_key"
	APIKeyTable  = "_api_keys"

	// ProviderAPIKey is the provider of the user that stands for an API key. Use
	// User.IsAPIKey to recognize it, because accounts can have any provider.
	ProviderAPIKey = "api_key"
)

// APIKey lets a program use the API with the roles of the key. The key itself is not
// stored. Queries return no hash, so that it does not leave the server by mistake.
type APIKey struct {
	_          any        `json:"-" fs:"name=_api_key;namespace=_api_keys;label_field=name;disable_timestamp"`
	ID         uuid.UUID  `json:"id" fs:"type=uuid"`
	Name       string     `json:"name" fs:"size=255"`
	KeyID      string     `json:"key_id" fs:"size=32"` // the public part of the key
	KeyHash    string     `json:"key_hash,omitempty" fs:"size=64" fs.getter:"$context.Value('keepapikeyhash') == 'true' ? $args.Value : $undefined"`
	RoleIDs    []string   `json:"role_ids" fs:"type=json"`
	CreatedBy  uuid.UUID  `json:"created_by" fs:"type=uuid"`
	CreatedAt  *time.Time `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty" fs:"optional"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty" fs:"optional"`
	LastUsedIP string     `json:"last_used_ip,omitempty" fs:"size=64;optional"`
}

func (k APIKey) Schema() *schema.Schema {
	return &schema.Schema{
		Fields: []*schema.Field{},
		DB: &schema.SchemaDB{
			Indexes: []*schema.SchemaDBIndex{
				// Every key is found by its public part.
				{
					Name:    "idx_api_key_key_id",
					Unique:  true,
					Columns: []string{"key_id"},
				},
			},
		},
	}
}

// NewAPIKeyUser returns the user of a request that is sent with an API key. It has
// the ID of the key, which no account has. Root roles do not count for a key.
func NewAPIKeyUser(id uuid.UUID, keyID string, creatorID uuid.UUID, roles []*Role) *User {
	user := &User{
		ID:           id,
		Username:     ProviderAPIKey + ":" + keyID,
		Provider:     ProviderAPIKey,
		Active:       true,
		RoleIDs:      []uuid.UUID{},
		Roles:        []*Role{},
		apiKeyOwner:  creatorID,
		isAPIKeyUser: true,
	}
	for _, role := range roles {
		if !role.Root {
			user.Roles = append(user.Roles, role)
			user.RoleIDs = append(user.RoleIDs, role.ID)
		}
	}

	return user
}

// IsAPIKey reports whether the user is an API key and not a person with an account.
func (u *User) IsAPIKey() bool {
	return u != nil && u.isAPIKeyUser
}

// APIKeyCreatorID returns the ID of the user who created the API key. The account may
// not exist anymore. It is a zero UUID if the user is not an API key.
func (u *User) APIKeyCreatorID() uuid.UUID {
	if !u.IsAPIKey() {
		return uuid.Nil
	}

	return u.apiKeyOwner
}

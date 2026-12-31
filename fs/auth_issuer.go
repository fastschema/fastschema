package fs

import (
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

const (
	// AuthIssuerSchema is the name of the schema of AuthIssuer. It is not available in
	// the content API, for anyone.
	AuthIssuerSchema = "_auth_issuer"
	AuthIssuerTable  = "_auth_issuers"
)

// AuthIssuer is the issuer that the accounts of a provider with OpenID Connect belong to.
// The same ID of another issuer is another person.
type AuthIssuer struct {
	_        any       `json:"-" fs:"name=_auth_issuer;namespace=_auth_issuers;label_field=provider;disable_timestamp"`
	ID       uuid.UUID `json:"id" fs:"type=uuid"` // made of the provider
	Provider string    `json:"provider" fs:"size=64"`
	Issuer   string    `json:"issuer" fs:"size=255"`
}

func (i AuthIssuer) Schema() *schema.Schema {
	return &schema.Schema{Fields: []*schema.Field{}}
}

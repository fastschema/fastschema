package authservice

import (
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOtherPerson(t *testing.T) {
	provider, err := auth.NewOIDCAuthProvider("corp", fs.Map{
		"type": "oidc", "issuer": "https://login.example.com", "client_id": "id",
	}, "", nil)
	require.NoError(t, err)
	stored := &fs.User{ProviderID: "abc"}
	assert.False(t, otherPerson(provider, stored, &fs.User{ProviderID: "abc"}))
	assert.True(t, otherPerson(provider, stored, &fs.User{ProviderID: "ABC"}))
	assert.True(t, otherPerson(provider, stored, &fs.User{ProviderID: "\u00e4bc"}))
	assert.False(t, otherPerson(nil, stored, &fs.User{ProviderID: "ABC"}), "the database decides for the other providers")
}

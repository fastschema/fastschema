package authservice

import (
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
)

func TestOtherPerson(t *testing.T) {
	stored := &fs.User{ProviderID: "abc", ProviderIssuer: "https://a.example.com"}
	assert.Empty(t, otherPerson(stored, &fs.User{ProviderID: "abc", ProviderIssuer: "https://a.example.com"}))
	assert.Empty(t, otherPerson(&fs.User{ProviderID: "abc"}, &fs.User{ProviderID: "abc"}), "a provider without issuers")

	assert.Contains(t, otherPerson(stored, &fs.User{ProviderID: "ABC", ProviderIssuer: "https://a.example.com"}), "case")
	for _, issuer := range []string{"https://b.example.com", "https://a.example.com/", ""} {
		reason := otherPerson(stored, &fs.User{ProviderID: "abc", ProviderIssuer: issuer})
		assert.Contains(t, reason, `"https://a.example.com"`)
		assert.Contains(t, reason, `"`+issuer+`"`)
	}
	assert.Contains(t, otherPerson(&fs.User{ProviderID: "abc"}, stored), "provider_issuer")
}

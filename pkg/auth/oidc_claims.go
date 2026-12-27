package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"slices"
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"golang.org/x/oauth2"
)

// maxProfileText is the size of the columns. MySQL refuses longer values.
const maxProfileText = 255

type oidcClaims map[string]any

func (claims oidcClaims) text(name string) string {
	text, _ := claims[name].(string)
	return text
}

// profile returns a claim that is shown to people, or nothing if it can not be stored.
func (claims oidcClaims) profile(name string) string {
	text := strings.TrimSpace(claims.text(name))
	if len(text) > maxProfileText {
		return ""
	}

	return text
}

// addUserInfo asks for the profile if the ID token has no email. Many providers only put
// it there on request.
func (op *OIDCAuthProvider) addUserInfo(
	ctx context.Context,
	connection *oidcConnection,
	token *oauth2.Token,
	claims oidcClaims,
) error {
	if _, ok := claims["email"]; ok || !connection.hasUserInfo || !slices.Contains(op.config.Scopes, "email") {
		return nil
	}

	info, err := connection.provider.UserInfo(ctx, oauth2.StaticTokenSource(token))
	if err != nil {
		return err
	}
	infoClaims := oidcClaims{}
	if err := info.Claims(&infoClaims); err != nil {
		return err
	}
	// This answer is not signed for the login, so it could be about someone else.
	if infoClaims.text("sub") != claims.text("sub") {
		return errors.New("the user info has another sub than the ID token")
	}

	// It is about the email next to it, and the ID token has none.
	delete(claims, "email_verified")
	for name, value := range infoClaims {
		if _, ok := claims[name]; !ok {
			claims[name] = value
		}
	}

	return nil
}

// email returns the email if it belongs to the person for sure.
func (op *OIDCAuthProvider) email(claims oidcClaims) string {
	verified, known := claims["email_verified"]
	if !known {
		verified = op.config.AssumeEmailVerified
	}
	// Some providers send the text "true".
	if verified != true && verified != "true" {
		return ""
	}

	email := claims.profile("email")
	if !utils.IsValidEmail(email) {
		return ""
	}

	return email
}

func (op *OIDCAuthProvider) user(claims oidcClaims) *fs.User {
	email := op.email(claims)
	providerUsername := claims.profile(op.config.UsernameClaim)
	username := providerUsername
	// Nobody can check a user name. It must not look like the email of someone else.
	if username == "" || strings.Contains(username, "@") && !strings.EqualFold(username, email) {
		username = email
	}
	if username == "" {
		username = FallbackUsername(op.name, claims.text("sub"))
	}

	picture := claims.profile(op.config.PictureClaim)
	if address, err := url.Parse(picture); err != nil || address.Scheme != "https" && address.Scheme != "http" {
		picture = ""
	}

	return &fs.User{
		Provider:             op.name,
		ProviderID:           claims.text("sub"),
		ProviderIssuer:       op.config.Issuer,
		ProviderUsername:     providerUsername,
		ProviderProfileImage: picture,

		Username:  username,
		Email:     email,
		FirstName: claims.profile(op.config.FirstNameClaim),
		LastName:  claims.profile(op.config.LastNameClaim),
		Active:    true,
	}
}

// FallbackUsername returns a user name for an account of a provider that has no other
// one, or whose name is taken.
func FallbackUsername(provider, id string) string {
	if len(provider)+1+len(id) > maxProfileText {
		sum := sha256.Sum256([]byte(id))
		id = hex.EncodeToString(sum[:])
	}

	return provider + "_" + id
}

package auth

import (
	"context"
	"crypto/subtle"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/fastschema/fastschema/pkg/errors"
	"golang.org/x/oauth2"
)

const (
	// oidcClockSkew is how much the clocks of the app and the provider can differ.
	oidcClockSkew = time.Minute
	maxSubject    = 255
)

// oidcAlgorithms never contains "none" or an algorithm with a shared secret, whatever
// the provider says that it supports.
var oidcAlgorithms = []string{
	oidc.RS256, oidc.RS384, oidc.RS512,
	oidc.PS256, oidc.PS384, oidc.PS512,
	oidc.ES256, oidc.ES384, oidc.ES512,
	oidc.EdDSA,
}

// checkedClaims are the claims that decide whether a token is valid and whose it is.
var checkedClaims = []string{"iss", "sub", "aud", "azp", "exp", "iat", "nbf", "nonce", "at_hash"}

// verifyToken checks an ID token for one of the clients. The library checks the
// signature, the issuer and exp. The rest is up to the caller.
func (op *OIDCAuthProvider) verifyToken(
	ctx context.Context,
	connection *oidcConnection,
	raw string,
	clientIDs []string,
) (*oidc.IDToken, oidcClaims, error) {
	verifier := oidc.NewVerifier(op.config.Issuer, connection.keys, &oidc.Config{
		SupportedSigningAlgs: oidcAlgorithms,
		SkipClientIDCheck:    true, // see checkAudience
		Now:                  func() time.Time { return time.Now().Add(-oidcClockSkew) },
	})
	token, err := verifier.Verify(ctx, raw)
	if err != nil {
		return nil, nil, err
	}
	claims := oidcClaims{}
	if err := token.Claims(&claims); err != nil {
		return nil, nil, err
	}

	// The library reads names of claims without regard to case. A claim such as "SUB",
	// which a provider may let people choose, must not replace the real one.
	for name := range claims {
		for _, checked := range checkedClaims {
			if name != checked && strings.EqualFold(name, checked) {
				return nil, nil, fmt.Errorf("the claim %q is not allowed", name)
			}
		}
	}
	if err := checkSubject(token.Subject); err != nil {
		return nil, nil, err
	}
	if _, ok := claims["iat"]; !ok || token.IssuedAt.After(time.Now().Add(oidcClockSkew)) {
		return nil, nil, errors.New("the claim iat is missing or in the future")
	}

	return token, claims, checkAudience(token.Audience, claims, clientIDs)
}

func checkSubject(subject string) error {
	if strings.TrimSpace(subject) == "" || len(subject) > maxSubject || strings.ContainsFunc(subject, unicode.IsControl) {
		return errors.New("the claim sub is missing or not valid")
	}

	return nil
}

func checkAudience(audience []string, claims oidcClaims, clientIDs []string) error {
	if !slices.ContainsFunc(audience, func(id string) bool { return slices.Contains(clientIDs, id) }) {
		return fmt.Errorf("the audience %q does not contain the client", audience)
	}

	// azp is the client that got the token.
	azp, ok := claims["azp"]
	if !ok && len(audience) > 1 {
		return errors.New("the claim azp is missing, but there is more than one audience")
	}
	if id, _ := azp.(string); ok && !slices.Contains(clientIDs, id) {
		return fmt.Errorf("the claim azp is %q and not the client", fmt.Sprint(azp))
	}

	return nil
}

// verifyLogin checks the ID token that belongs to a login in the browser.
func (op *OIDCAuthProvider) verifyLogin(
	ctx context.Context,
	connection *oidcConnection,
	token *oauth2.Token,
	nonce string,
) (oidcClaims, error) {
	raw, _ := token.Extra("id_token").(string)
	if raw == "" {
		return nil, errors.New("the answer has no id_token")
	}
	idToken, claims, err := op.verifyToken(ctx, connection, raw, []string{op.config.ClientID})
	if err != nil {
		return nil, err
	}

	if subtle.ConstantTimeCompare([]byte(claims.text("nonce")), []byte(nonce)) != 1 {
		return nil, errors.New("the nonce is not the one of the login")
	}
	if idToken.AccessTokenHash != "" {
		if err := idToken.VerifyAccessToken(token.AccessToken); err != nil {
			return nil, fmt.Errorf("the access token does not belong to the ID token: %w", err)
		}
	}

	return claims, nil
}

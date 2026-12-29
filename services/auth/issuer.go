package authservice

import (
	"context"
	"fmt"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/missingtable"
	"github.com/google/uuid"
)

// oidcProvider returns the provider if it uses OpenID Connect, or nil.
func (as *AuthService) oidcProvider(name string) *auth.OIDCAuthProvider {
	if as.GetAuthProvider == nil {
		return nil
	}

	provider, _ := as.GetAuthProvider(name).(*auth.OIDCAuthProvider)
	return provider
}

// checkIssuer refuses a login if the accounts of the provider belong to another issuer.
// The config can lead to another one than before, whose IDs belong to other people.
func (as *AuthService) checkIssuer(c fs.Context, provider *auth.OIDCAuthProvider) error {
	stored, err := as.storedIssuer(c, provider)
	if err != nil {
		return missingtable.Error(
			c, as.DB(), err,
			"The table for the issuers of OpenID Connect does not exist. Generate the migration for it and apply it, or set DB_MIGRATION_MODE=auto",
			fs.AuthIssuerTable,
		)
	}

	switch stored {
	case provider.Issuer():
		return nil
	case "":
		c.Logger().Errorf(
			"auth provider %s: login refused: there are accounts of this provider, but no stored issuer. If they are older than the first login, for example of another provider with this name, use another name. If the table _auth_issuers was not copied with the users, copy it too",
			provider.Name(),
		)
	default:
		accounts, err := as.countAccounts(c, provider.Name())
		if err != nil {
			return err
		}
		if accounts == 0 {
			// The row stays, because an instance with the stored issuer could be about to
			// create an account.
			c.Logger().Errorf(
				"auth provider %s: login refused: the first login has stored the issuer %q, but the issuer in the config is %q. If the stored one was a mistake, set it as previous_issuer. This is safe, because there are no accounts of this provider",
				provider.Name(), stored, provider.Issuer(),
			)
			break
		}
		c.Logger().Errorf(
			"auth provider %s: login refused: the accounts belong to the issuer %q, but the issuer in the config is %q",
			provider.Name(), stored, provider.Issuer(),
		)
	}

	return errors.Unauthorized(auth.MSG_PROVIDER_NOT_USABLE)
}

func (as *AuthService) countAccounts(ctx context.Context, provider string) (int, error) {
	return db.Builder[*fs.User](as.DB()).Where(db.EQ("provider", provider)).Count(ctx)
}

// storedIssuer returns the issuer of the accounts of a provider. The first login stores
// it. It is empty if there are accounts from before that.
func (as *AuthService) storedIssuer(c fs.Context, provider *auth.OIDCAuthProvider) (string, error) {
	issuers := as.issuers()
	name, issuer, previous := provider.Name(), provider.Issuer(), provider.PreviousIssuer()
	stored, err := issuers.get(c, name)
	if err != nil {
		return "", err
	}

	switch {
	case stored == "":
		count, err := as.countAccounts(c, name)
		if err != nil {
			return "", err
		}
		// If the account is from another login a moment ago, the issuer is there now.
		if count == 0 {
			if err := issuers.add(c, name, issuer); err != nil {
				return "", err
			}
		}
	case stored != issuer && stored == previous:
		replaced, err := issuers.replace(c, name, previous, issuer)
		if err != nil {
			return "", err
		}
		if replaced {
			c.Logger().Warn(fmt.Sprintf(
				"auth provider %s: the accounts of the issuer %q belong to %q from now on, because of previous_issuer",
				name, previous, issuer,
			))
		}
	default:
		return stored, nil
	}

	// Another instance, maybe with another config, can have been faster.
	return issuers.get(c, name)
}

// issuerStore has the statements for the issuers. Hooks and the audit log are for
// content, so they do not see them.
type issuerStore struct{ client db.Client }

func (as *AuthService) issuers() issuerStore {
	client := as.DB()
	if hooked, ok := client.(interface{ WithoutHooks() db.Client }); ok {
		client = hooked.WithoutHooks()
	}

	return issuerStore{client}
}

// issuerID is the same on all instances, so that they cannot create two rows for a
// provider.
func issuerID(provider string) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("fastschema:auth-issuer:"+provider))
}

func (s issuerStore) exec(ctx context.Context, builder sql.Querier) (changed bool, err error) {
	query, args := builder.Query()
	result, err := s.client.Exec(ctx, query, args...)
	if err != nil {
		return false, err
	}

	affected, err := result.RowsAffected()
	return affected > 0, err
}

// get returns an empty text if no issuer is stored.
func (s issuerStore) get(ctx context.Context, provider string) (string, error) {
	build := sql.Dialect(s.client.Dialect())
	query, args := build.Select("issuer").From(build.Table(fs.AuthIssuerTable)).
		Where(sql.EQ("id", issuerID(provider))).Query()
	rows, err := db.Query[*fs.AuthIssuer](ctx, s.client, query, args...)
	if err != nil || len(rows) == 0 {
		return "", err
	}

	return rows[0].Issuer, nil
}

// add does nothing if there is an issuer already.
func (s issuerStore) add(ctx context.Context, provider, issuer string) error {
	_, err := s.exec(ctx, sql.Dialect(s.client.Dialect()).Insert(fs.AuthIssuerTable).
		Columns("id", "provider", "issuer").Values(issuerID(provider), provider, issuer).
		OnConflict(sql.ConflictColumns("id"), sql.ResolveWithIgnore()))

	return err
}

// replace returns false if the stored issuer is not the previous one anymore.
func (s issuerStore) replace(ctx context.Context, provider, previous, issuer string) (bool, error) {
	return s.exec(ctx, sql.Dialect(s.client.Dialect()).Update(fs.AuthIssuerTable).Set("issuer", issuer).
		Where(sql.And(sql.EQ("id", issuerID(provider)), sql.EQ("issuer", previous))))
}

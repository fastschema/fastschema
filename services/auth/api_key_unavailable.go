package authservice

import (
	"context"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/missingtable"
)

// apiKeysFailed returns the answer for an error of the database to a root user who manages
// API keys. A request that uses a key does not get it, because anyone can send one.
func (as *AuthService) apiKeysFailed(ctx context.Context, err error) error {
	return missingtable.Error(
		ctx, as.DB(), err,
		"The table for API keys does not exist. Generate the migration for it and apply it, or set DB_MIGRATION_MODE=auto",
		fs.APIKeyTable,
	)
}

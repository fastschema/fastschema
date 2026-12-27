package fastschema

import (
	"context"
	"errors"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/schema"
)

// reloadClient returns a client for the new schemas. The client says how it was created,
// because the app ignores its DBConfig if it got a ready client in Config.DB.
func reloadClient(
	ctx context.Context,
	client db.Client,
	appConfig *db.Config,
	schemaBuilder *schema.Builder,
	changes *db.Changes,
) (db.Client, error) {
	config := client.Config()
	if config == nil {
		config = appConfig
	}

	reloaded, err := client.Reload(ctx, schemaBuilder, changes, config != nil && config.DisableForeignKeys)
	if err != nil {
		return nil, err
	}
	// The app cannot work without a client, so it keeps the old one.
	if reloaded == nil {
		return nil, errors.New("the database client cannot be reloaded: it returned no new client")
	}

	return reloaded, nil
}

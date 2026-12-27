package webhookservice

import (
	"context"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
)

// failed returns the answer for an error of the database. With manual migrations, the
// tables do not exist until somebody creates them, so the answer tells what to do.
func (ws *WebhookService) failed(ctx context.Context, err error) error {
	client, ok := ws.app.DB().(interface {
		HasTable(ctx context.Context, name string) (bool, error)
	})
	if ok {
		for _, table := range []string{fs.WebhookTable, fs.WebhookDeliveryTable} {
			if exists, checkErr := client.HasTable(ctx, table); checkErr == nil && !exists {
				return errors.ServiceUnavailable(
					"The tables for webhooks do not exist. Generate the migration for them and apply it, or set DB_MIGRATION_MODE=auto",
				)
			}
		}
	}

	return errors.InternalServerError().Wrap(err)
}

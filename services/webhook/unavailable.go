package webhookservice

import (
	"context"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/missingtable"
)

// failed returns the answer for an error of the database.
func (ws *WebhookService) failed(ctx context.Context, err error) error {
	return missingtable.Error(
		ctx, ws.app.DB(), err,
		"The tables for webhooks do not exist. Generate the migration for them and apply it, or set DB_MIGRATION_MODE=auto",
		fs.WebhookTable, fs.WebhookDeliveryTable,
	)
}

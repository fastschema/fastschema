package webhookservice

import (
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/pkg/webhook"
	"github.com/google/uuid"
)

const (
	maxWebhooks = 100
	// previousSecretLifetime is how long the old secret can be used after a rotation.
	previousSecretLifetime = 24 * time.Hour
)

// List returns all webhooks.
func (ws *WebhookService) List(c fs.Context, _ any) (*WebhookList, error) {
	if err := ws.checkAccess(c); err != nil {
		return nil, err
	}

	webhooks, err := db.Builder[*fs.Webhook](ws.app.DB()).Order("-id").Get(c)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}

	return &WebhookList{Items: utils.Map(webhooks, describeWebhook)}, nil
}

// Create adds a webhook. The answer has its secret.
func (ws *WebhookService) Create(c fs.Context, input *WebhookInput) (*WebhookInfo, error) {
	if err := ws.checkAccess(c); err != nil {
		return nil, err
	}

	data, err := ws.validate(input, nil)
	if err != nil {
		return nil, err
	}

	count, err := db.Builder[*fs.Webhook](ws.app.DB()).Count(c)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	if count >= maxWebhooks {
		return nil, errors.UnprocessableEntity("There are already %d webhooks. Delete those that are not needed", count)
	}

	secret, encrypted, err := ws.newSecret()
	if err != nil {
		return nil, err
	}

	if data.Get("active") == nil {
		data.Set("active", true)
	}
	data.Set("secret", encrypted).Set("created_by", c.User().ID)
	created, err := db.Create[*fs.Webhook](c, ws.app.DB(), data)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	ws.Refresh(c)

	return ws.withSecret(c, created.ID, secret)
}

// Update changes the fields that the input has.
func (ws *WebhookService) Update(c fs.Context, input *WebhookInput) (*WebhookInfo, error) {
	current, err := ws.webhook(c)
	if err != nil {
		return nil, err
	}

	data, err := ws.validate(input, current)
	if err != nil {
		return nil, err
	}
	if !data.Empty() {
		if _, err := db.Update[*fs.Webhook](c, ws.app.DB(), data, []*db.Predicate{db.EQ("id", current.ID)}); err != nil {
			return nil, errors.InternalServerError().Wrap(err)
		}
		ws.Refresh(c)
		ws.wake()
	}

	return ws.withSecret(c, current.ID, "")
}

// Delete removes a webhook and its deliveries.
func (ws *WebhookService) Delete(c fs.Context, _ any) (*WebhookInfo, error) {
	current, err := ws.webhook(c)
	if err != nil {
		return nil, err
	}

	err = db.WithTx(ws.app.DB(), c, func(tx db.Client) error {
		if _, err := db.Delete[*fs.Webhook](c, tx, []*db.Predicate{db.EQ("id", current.ID)}); err != nil {
			return err
		}

		// With soft deletes, the record with the secret is still there.
		build := sql.Dialect(tx.Dialect())
		if _, err := exec(c, tx, build.Delete(fs.WebhookTable).Where(sql.EQ("id", current.ID))); err != nil {
			return err
		}
		_, err := exec(c, tx, build.Delete(fs.WebhookDeliveryTable).Where(sql.EQ("webhook_id", current.ID)))
		return err
	})
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	ws.Refresh(c)

	return describeWebhook(current), nil
}

// Rotate replaces the secret. For a day, messages are signed with both, so that the
// receiver can change it at any time.
func (ws *WebhookService) Rotate(c fs.Context, _ any) (*WebhookInfo, error) {
	current, err := ws.webhook(c)
	if err != nil {
		return nil, err
	}

	secret, encrypted, err := ws.newSecret()
	if err != nil {
		return nil, err
	}

	data := entity.New().Set("secret", encrypted).Set("previous_secret", "").Set("previous_until", 0)
	// After a change of the APP_KEY, the current secret is lost.
	if _, err := utils.Decrypt(current.Secret, ws.app.Key()); err == nil {
		data.Set("previous_secret", current.Secret).
			Set("previous_until", time.Now().Add(previousSecretLifetime).UnixMilli())
	}

	model, err := ws.app.DB().Model(fs.WebhookSchema)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	// Of two rotations at the same time, one would store a secret that nobody has seen.
	affected, err := model.Mutation().
		Where(db.EQ("id", current.ID), db.EQ("secret", current.Secret)).
		Update(c, data)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	if affected == 0 {
		return nil, errors.UnprocessableEntity("The secret was rotated by another request at the same time")
	}

	return ws.withSecret(c, current.ID, secret)
}

func (ws *WebhookService) newSecret() (secret, encrypted string, err error) {
	if secret, err = webhook.NewSecret(); err != nil {
		return "", "", errors.InternalServerError().Wrap(err)
	}
	if encrypted, err = utils.Encrypt(secret, ws.app.Key()); err != nil {
		return "", "", errors.UnprocessableEntity(
			"The secret of a webhook cannot be encrypted: the APP_KEY must have 16, 24 or 32 characters",
		)
	}

	return secret, encrypted, nil
}

// webhook returns the webhook in the URL with its secrets.
func (ws *WebhookService) webhook(c fs.Context) (*fs.Webhook, error) {
	if err := ws.checkAccess(c); err != nil {
		return nil, err
	}

	id, err := uuid.Parse(c.Arg("id"))
	if err != nil {
		return nil, errors.BadRequest("Invalid ID of a webhook")
	}

	webhooks, err := webhooksWithSecrets(c, ws.app.DB(), db.EQ("id", id))
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	if len(webhooks) == 0 {
		return nil, errors.NotFound("Webhook not found")
	}

	return webhooks[0], nil
}

// withSecret returns the stored webhook with a secret to show, if there is one.
func (ws *WebhookService) withSecret(c fs.Context, id uuid.UUID, secret string) (*WebhookInfo, error) {
	stored, err := db.Builder[*fs.Webhook](ws.app.DB()).Where(db.EQ("id", id)).First(c)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}

	info := describeWebhook(stored)
	if secret != "" {
		c.Header("Cache-Control", "no-store")
		info.Secret = secret
	}

	return info, nil
}

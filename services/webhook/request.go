package webhookservice

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/outbound"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/pkg/webhook"
)

const (
	userAgent = "FastSchema-Webhook"
	// maxAnswerSize is how much of the body of an answer is stored.
	maxAnswerSize = 1 << 10
)

// answer is the result of an attempt.
type answer struct {
	status     int // 0 without a response
	duration   time.Duration
	err        string // empty if the receiver has accepted the message
	body       string
	retryAfter time.Duration
}

// request sends a delivery once.
func (ws *WebhookService) request(ctx context.Context, hook *fs.Webhook, delivery *fs.WebhookDelivery) (a answer) {
	started := time.Now()
	defer func() { a.duration = time.Since(started) }()

	secrets, err := ws.secrets(hook, started)
	if err != nil {
		return answer{err: err.Error()}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook.URL, strings.NewReader(delivery.Payload))
	if err != nil {
		return answer{err: "the URL is not valid"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if err := webhook.SetHeaders(req.Header, delivery.ID.String(), started, []byte(delivery.Payload), secrets...); err != nil {
		return answer{err: err.Error()}
	}

	res, err := ws.client.Do(req, outbound.Options{Timeout: ws.config.RequestTimeout()})
	if err != nil {
		return answer{err: requestError(err)}
	}
	defer func() { _ = res.Body.Close() }()

	a.status = res.StatusCode
	a.retryAfter = parseRetryAfter(res.Header, time.Now())
	// The status counts, so an error while the body is read is not important.
	body, _ := io.ReadAll(io.LimitReader(res.Body, maxAnswerSize))
	a.body = plainText(body)

	switch {
	case a.status >= 200 && a.status < 300:
	case a.status >= 300 && a.status < 400:
		a.err = fmt.Sprintf("the receiver answered with status %d, redirects are not followed", a.status)
	default:
		a.err = fmt.Sprintf("the receiver answered with status %d", a.status)
	}

	return a
}

// requestError returns a text without the addresses that the host resolves to.
func requestError(err error) string {
	var requestErr *outbound.Error
	if errors.As(err, &requestErr) {
		return requestErr.Error()
	}

	return "the request failed"
}

// plainText returns the text without what a database or a terminal cannot show.
func plainText(body []byte) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, strings.ToValidUTF8(string(body), ""))
}

// secrets returns the secrets to sign with, the current one first.
func (ws *WebhookService) secrets(hook *fs.Webhook, now time.Time) ([]string, error) {
	secret, err := utils.Decrypt(hook.Secret, ws.app.Key())
	if err != nil {
		return nil, errors.New("the secret cannot be decrypted. If the APP_KEY was changed, rotate the secret")
	}

	secrets := []string{secret}
	if hook.PreviousSecret != "" && now.UnixMilli() < hook.PreviousUntil {
		if previous, err := utils.Decrypt(hook.PreviousSecret, ws.app.Key()); err == nil {
			secrets = append(secrets, previous)
		}
	}

	return secrets, nil
}

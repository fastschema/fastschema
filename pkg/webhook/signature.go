// Package webhook signs messages as described by the Standard Webhooks specification,
// so that receivers can use its libraries to verify them.
// See https://github.com/standard-webhooks/standard-webhooks.
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fastschema/fastschema/pkg/utils"
)

// The headers of a message.
const (
	HeaderID        = "Webhook-Id"
	HeaderTimestamp = "Webhook-Timestamp"
	HeaderSignature = "Webhook-Signature"
)

const (
	secretPrefix = "whsec_"
	secretSize   = 32 // bytes, the specification allows 24 to 64
)

var errInvalidSecret = errors.New("the secret of the webhook is not valid")

// NewSecret returns a random secret.
func NewSecret() (string, error) {
	key, err := utils.SecureRandomBytes(secretSize)
	if err != nil {
		return "", err
	}

	return secretPrefix + base64.StdEncoding.EncodeToString(key), nil
}

// Sign returns the signature of a message with one secret.
func Sign(secret, id string, timestamp time.Time, body []byte) (string, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, secretPrefix))
	if err != nil || len(key) == 0 {
		return "", errInvalidSecret
	}

	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + strconv.FormatInt(timestamp.Unix(), 10) + "."))
	mac.Write(body)

	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}

// SetHeaders sets the headers of a message. With several secrets it has a signature for
// each of them, so that a receiver can change its secret at any time.
func SetHeaders(header http.Header, id string, timestamp time.Time, body []byte, secrets ...string) error {
	signatures := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		signature, err := Sign(secret, id, timestamp, body)
		if err != nil {
			return err
		}
		signatures = append(signatures, signature)
	}
	if len(signatures) == 0 {
		return errInvalidSecret
	}

	header.Set(HeaderID, id)
	header.Set(HeaderTimestamp, strconv.FormatInt(timestamp.Unix(), 10))
	header.Set(HeaderSignature, strings.Join(signatures, " "))

	return nil
}

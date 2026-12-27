package webhook_test

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/pkg/webhook"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The message that the tests of the Standard Webhooks libraries use.
const (
	vectorSecret    = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw" //nolint:gosec // public
	vectorID        = "msg_p5jXN8AQM9LWM0D4loKWxJek"
	vectorBody      = `{"test": 2432232314}`
	vectorSignature = "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
)

var vectorTime = time.Unix(1614265330, 0)

func TestSignVector(t *testing.T) {
	for _, secret := range []string{vectorSecret, strings.TrimPrefix(vectorSecret, "whsec_")} {
		signature, err := webhook.Sign(secret, vectorID, vectorTime, []byte(vectorBody))
		require.NoError(t, err)
		assert.Equal(t, vectorSignature, signature)
	}
}

func TestSetHeaders(t *testing.T) {
	other, err := webhook.NewSecret()
	require.NoError(t, err)
	otherSignature, err := webhook.Sign(other, vectorID, vectorTime, []byte(vectorBody))
	require.NoError(t, err)

	header := http.Header{}
	require.NoError(t, webhook.SetHeaders(header, vectorID, vectorTime, []byte(vectorBody), other, vectorSecret))
	assert.Equal(t, vectorID, header.Get("webhook-id"))
	assert.Equal(t, "1614265330", header.Get("webhook-timestamp"))
	assert.Equal(t, otherSignature+" "+vectorSignature, header.Get("webhook-signature"))
}

func TestInvalidSecrets(t *testing.T) {
	for _, secret := range []string{"", "whsec_", "whsec_not base64"} {
		header := http.Header{}
		err := webhook.SetHeaders(header, vectorID, vectorTime, nil, secret)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "base64")
		assert.Empty(t, header)
	}
	assert.Error(t, webhook.SetHeaders(http.Header{}, vectorID, vectorTime, nil))
}

func TestNewSecret(t *testing.T) {
	first, err := webhook.NewSecret()
	require.NoError(t, err)
	second, err := webhook.NewSecret()
	require.NoError(t, err)
	assert.NotEqual(t, first, second)

	key, found := strings.CutPrefix(first, "whsec_")
	require.True(t, found)
	decoded, err := base64.StdEncoding.DecodeString(key)
	require.NoError(t, err)
	assert.Len(t, decoded, 32)
}

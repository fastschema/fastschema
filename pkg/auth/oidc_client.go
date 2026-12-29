package auth

import (
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/fastschema/fastschema/pkg/errors"
	"golang.org/x/oauth2"
)

const maxLoggedError = 300

// oidcLimits protect the app from a slow provider, and the provider from many requests.
type oidcLimits struct {
	request      time.Duration // the longest time for one request
	retry        time.Duration // from a failed discovery until the next one
	keysDelay    time.Duration // the shortest time between two requests for the keys
	keysLifetime time.Duration // how long a key works after the provider has removed it
}

var defaultOIDCLimits = oidcLimits{
	request:      10 * time.Second,
	retry:        5 * time.Second,
	keysDelay:    5 * time.Second,
	keysLifetime: time.Hour,
}

// newOIDCClient returns the client for all requests to a provider. The libraries read
// answers completely, so the limits have to be here.
func newOIDCClient(limits oidcLimits) *http.Client {
	return &http.Client{
		Timeout:   limits.request,
		Transport: limitedTransport{},
		// The answer of another address would not be the one of the provider.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type limitedTransport struct{}

func (limitedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	resp.Body = &limitedBody{ReadCloser: resp.Body, left: maxResponseSize}

	return resp, nil
}

// limitedBody fails at the limit. A shorter answer would look complete.
type limitedBody struct {
	io.ReadCloser

	left int
}

func (b *limitedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.left -= n; b.left < 0 {
		return 0, errors.New("response is too large")
	}

	return n, err
}

// oidcErrorCode is an error such as invalid_grant. The form has no room for a token or
// for a secret in any encoding.
var oidcErrorCode = regexp.MustCompile(`^[a-z_]{1,64}$`)

// logText returns an error for the log. Errors of the libraries contain the answer of
// the provider, which can be long and have any characters.
func (op *OIDCAuthProvider) logText(err error) string {
	text := err.Error()
	var answer *oauth2.RetrieveError
	if errors.As(err, &answer) {
		// The rest of the answer can repeat the request with the secret. This includes the
		// description of the error.
		text = "the token endpoint answered " + statusText(answer.Response.StatusCode)
		if oidcErrorCode.MatchString(answer.ErrorCode) {
			text += ": " + answer.ErrorCode
		}
	}
	if op.config.ClientSecret != "" {
		text = strings.ReplaceAll(text, op.config.ClientSecret, "[secret]")
	}
	if len(text) > maxLoggedError {
		text = text[:maxLoggedError] + "..."
	}

	return strconv.QuoteToGraphic(text)
}

var statusOfUserInfo = regexp.MustCompile(`^\d{3}\b`)

// userInfoError returns an error of the library without the answer of the provider. The
// answer can repeat the access token.
func userInfoError(err error) error {
	status, convErr := strconv.Atoi(statusOfUserInfo.FindString(err.Error()))
	if convErr != nil {
		return err
	}

	return errors.New("the user info endpoint answered " + statusText(status))
}

// statusText does not use the text that the provider sends with the status.
func statusText(code int) string {
	return strings.TrimSpace(strconv.Itoa(code) + " " + http.StatusText(code))
}

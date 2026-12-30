package restfulresolver

import (
	"slices"
	"strings"
	"unicode"

	"github.com/fastschema/fastschema/pkg/apikey"
)

const redactedQuery = "[REDACTED]"

var (
	// secretQueryParts mark a parameter wherever they are in its name.
	secretQueryParts = []string{"token", "password", "passwd", "passphrase", "secret", "signature", "credential", "apikey"}
	// secretQueryWords mark a parameter if they are one of the words of its name,
	// such as "code" and "auth_code", but not "decode".
	secretQueryWords = []string{"code", "state", "key", "otp", "pin", "jwt", "sig", "auth", "authorization", "session", "assertion", "nonce"}
)

func isSecretQuery(name string) bool {
	name = strings.ToLower(name)
	for _, part := range secretQueryParts {
		if strings.Contains(name, part) {
			return true
		}
	}

	return slices.ContainsFunc(strings.FieldsFunc(name, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), func(word string) bool {
		return slices.Contains(secretQueryWords, word)
	})
}

// redactQueries removes the values that give access to an account, such as the
// code of a login provider, from the parameters of a request.
func redactQueries(queries map[string]string) map[string]string {
	for name, value := range queries {
		// API keys are not accepted in a URL, but clients try it.
		if value != "" && (isSecretQuery(name) || apikey.Is(value)) {
			queries[name] = redactedQuery
		}
	}

	return queries
}

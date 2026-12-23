package mailer

import (
	"testing"
	"time"
)

// SetSMTPTimeout changes the timeout until the end of the test.
func SetSMTPTimeout(t *testing.T, timeout time.Duration) {
	previous := smtpTimeout
	smtpTimeout = timeout
	t.Cleanup(func() { smtpTimeout = previous })
}

package outbound

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
)

var (
	// ErrAddressNotAllowed means that the host only has addresses that are neither
	// public nor allowed by the operator.
	ErrAddressNotAllowed = errors.New("the address of the host is not allowed")
	// ErrURLNotAllowed means that the URL is refused before any connection.
	ErrURLNotAllowed = errors.New("the URL is not allowed")
	// ErrInvalidHeader means that a header of the request has an invalid name or value.
	ErrInvalidHeader = errors.New("a request header is not valid")
	// ErrTooManyRedirects means that there are more redirects than Options.MaxRedirects.
	ErrTooManyRedirects = errors.New("too many redirects")
	// ErrResponseTooLarge is the error of reading a body after Options.MaxResponseSize.
	ErrResponseTooLarge = errors.New("the response is too large")

	// errUnreachable replaces the error of an address that is not allowed if the host
	// also has an allowed one.
	errUnreachable = errors.New("no allowed address of the host can be reached")
)

// Error is a failed request. Its text only has the host of the URL and a general
// reason, because it may reach a user: no resolved address, path, query or header.
// Unwrap returns the full error.
type Error struct {
	Host string
	Err  error
}

func (e *Error) Error() string {
	return "request to " + e.Host + " failed: " + reason(e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// refusedError is an error with a text that can be shown.
type refusedError struct {
	text string
	err  error
}

func (e *refusedError) Error() string { return e.text }
func (e *refusedError) Unwrap() error { return e.err }

func reason(err error) string {
	var refused *refusedError
	if errors.As(err, &refused) {
		return refused.text
	}

	for _, known := range []error{
		ErrAddressNotAllowed, ErrTooManyRedirects, ErrResponseTooLarge,
	} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}

	var (
		dnsErr  *net.DNSError
		opErr   *net.OpError
		certErr *tls.CertificateVerificationError
		netErr  net.Error
	)

	switch {
	case errors.Is(err, context.Canceled):
		return "the request was canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "the time limit was exceeded"
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return "the host was not found"
	case errors.As(err, &dnsErr):
		return "the name of the host could not be resolved"
	case errors.As(err, &certErr):
		return "the TLS certificate of the server is not valid"
	case errors.As(err, &opErr), errors.Is(err, errUnreachable):
		return "the connection failed"
	default:
		return "the server did not send a valid response"
	}
}

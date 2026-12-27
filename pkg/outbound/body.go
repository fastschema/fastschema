package outbound

import (
	"context"
	"errors"
	"io"
)

// limitedBody is the body of a response. Its errors have no addresses.
type limitedBody struct {
	body      io.ReadCloser
	remaining int64
	host      string
	cancel    context.CancelFunc
	err       error
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}

	// One more byte shows that the body goes on after the limit.
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining+1]
	}

	n, err := b.body.Read(p)
	if int64(n) > b.remaining {
		n, err = int(b.remaining), ErrResponseTooLarge
	}
	b.remaining -= int64(n)

	switch {
	case err == nil:
		return n, nil
	case errors.Is(err, io.EOF):
		b.err = io.EOF
	default:
		b.err = &Error{Host: b.host, Err: err}
	}
	b.cancel()

	return n, b.err
}

func (b *limitedBody) Close() error {
	defer b.cancel()
	return b.body.Close()
}

package thumbnail

import (
	"context"
	"errors"
	"io"
)

// reader reads parts of a source until the context is done.
type reader struct {
	ctx    context.Context
	source Source
	err    error // why the source could not be read
}

func (r *reader) open(offset, length int64) (io.ReadCloser, error) {
	stream, err := r.source.Open(r.ctx, offset, length)
	if err != nil {
		r.err = err
		return nil, err
	}

	return &part{ReadCloser: stream, reader: r, left: length}, nil
}

// readAt reads a small part of the source.
func (r *reader) readAt(data []byte, offset int64) error {
	if offset+int64(len(data)) > r.source.Size {
		return io.ErrUnexpectedEOF
	}

	stream, err := r.open(offset, int64(len(data)))
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()
	_, err = io.ReadFull(stream, data)

	return err
}

// part is what the decoders read. They only stop if it returns an error, also after the
// time is over.
type part struct {
	io.ReadCloser

	reader *reader
	left   int64
}

func (p *part) Read(data []byte) (int, error) {
	if err := p.reader.ctx.Err(); err != nil {
		p.reader.err = err
		return 0, err
	}
	if p.left <= 0 {
		return 0, io.EOF
	}

	n, err := p.ReadCloser.Read(data[:min(int64(len(data)), p.left)])
	p.left -= int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		p.reader.err = err
	}

	return n, err
}

// maxScans is far more than any encoder writes. Each scan of a progressive JPEG visits all
// blocks of the image, and needs only a few bytes for that.
const maxScans = 500

var errTooManyScans = errors.New("too many scans")

// scanLimiter ends a JPEG with too many scans.
type scanLimiter struct {
	reader io.Reader
	scans  int
	marker bool // the last byte was the first one of a marker
}

func (l *scanLimiter) Read(data []byte) (int, error) {
	n, err := l.reader.Read(data)
	for _, value := range data[:n] {
		if l.marker && value == markerSOS {
			l.scans++
		}
		l.marker = value == 0xff
	}
	if l.scans > maxScans {
		return 0, errTooManyScans
	}

	return n, err
}

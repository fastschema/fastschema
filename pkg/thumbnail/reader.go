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

	maxPixels int64 // Limits.MaxPixels, 0 for no limit
}

// check returns an error if the time is over.
func (r *reader) check() error {
	err := r.ctx.Err()
	if err != nil {
		r.err = err
	}

	return err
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
	if err := p.reader.check(); err != nil {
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

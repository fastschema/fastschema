package backup

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"slices"
)

// visitor gets the content of a backup. What it has got is only complete and unchanged if
// read returns no error.
type visitor struct {
	info func(info *Info) error
	// row gets the number of the table and a line without its line feed, which is only
	// valid during the call.
	row func(table int, line []byte) error
}

// read reads a whole backup. It accepts only what the writer writes, in the same order.
func read(r io.Reader, passphrase string, visit visitor) (*Info, *Manifest, error) {
	decrypted, err := decrypt(r, passphrase)
	if err != nil {
		return nil, nil, err
	}
	compressed := &countingReader{r: decrypted}
	unzipped, err := gzip.NewReader(compressed)
	if err != nil {
		return nil, nil, contentError(err)
	}
	content := &limitedReader{r: unzipped, compressed: compressed}
	b := &reader{tar: tar.NewReader(content), compressed: compressed, visit: visit}
	if err := b.readAll(); err != nil {
		return nil, nil, contentError(err)
	}

	// The end of the encrypted data has to be there as well, and nothing may follow.
	rest, err := io.Copy(io.Discard, content)
	if err != nil {
		return nil, nil, contentError(err)
	}
	if rest > maxTarPadding {
		return nil, nil, errors.New("the backup has more data after its end")
	}

	return b.info, b.manifest, nil
}

// maxTarPadding is what programs add at the end of a tar file.
const maxTarPadding = 10 << 10

// visitError is an error of the visitor. That of a database can look like the end of a file.
type visitError struct{ error }

func (e visitError) Unwrap() error { return e.error }

func contentError(err error) error {
	var visit visitError
	if errors.As(err, &visit) {
		return err
	}
	for _, damaged := range []error{gzip.ErrChecksum, gzip.ErrHeader, tar.ErrHeader, io.EOF, io.ErrUnexpectedEOF} {
		if errors.Is(err, damaged) {
			return errChanged
		}
	}

	return err
}

type reader struct {
	tar        *tar.Reader
	compressed *countingReader
	visit      visitor
	info       *Info
	manifest   *Manifest
	infoSum    [sha256.Size]byte
}

func (b *reader) readAll() error {
	header, err := b.tar.Next()
	if err != nil {
		return err
	}
	content, err := b.readJSON(header, infoFile)
	if err != nil {
		return err
	}
	b.infoSum = sha256.Sum256(content)
	if b.info, err = parseInfo(content); err != nil {
		return err
	}
	if b.visit.info != nil {
		if err := b.visit.info(b.info); err != nil {
			return visitError{err}
		}
	}

	if header, err = b.tar.Next(); err != nil {
		return err
	}
	counts := make([]Count, len(b.info.Tables))
	for i := range b.info.Tables {
		if counts[i], header, err = b.readTable(i, header); err != nil {
			return err
		}
	}

	if content, err = b.readJSON(header, manifestFile); err != nil {
		return err
	}
	b.manifest = &Manifest{}
	if err := json.Unmarshal(content, b.manifest); err != nil {
		return fmt.Errorf("%s: %w", manifestFile, err)
	}
	if b.manifest.InfoSHA256 != hex.EncodeToString(b.infoSum[:]) {
		return fmt.Errorf("the checksum of %s is wrong", infoFile)
	}
	if !slices.Equal(b.manifest.Tables, counts) {
		return errors.New("the number of rows or the checksum of a table is wrong")
	}
	if _, err := b.tar.Next(); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return errors.New("the backup has a file after its end")
	}

	return nil
}

func checkEntry(header *tar.Header, name string) error {
	if header.Name != name || header.Typeflag != tar.TypeReg {
		return fmt.Errorf("the backup has the entry %q instead of the file %s", header.Name, name)
	}

	return nil
}

func (b *reader) readJSON(header *tar.Header, name string) ([]byte, error) {
	if err := checkEntry(header, name); err != nil {
		return nil, err
	}
	if header.Size > maxInfoSize {
		return nil, fmt.Errorf("%s has %d bytes, the limit is %d", name, header.Size, maxInfoSize)
	}

	content, err := io.ReadAll(b.tar)
	if err == nil && len(content) > maxDenseInfo && int64(len(content)) > b.compressed.n {
		return nil, fmt.Errorf("%s is larger than the compressed file", name)
	}

	return content, err
}

// readTable reads the parts of a table, which has none if it has no rows, and returns the
// header of the file after them.
func (b *reader) readTable(table int, header *tar.Header) (count Count, next *tar.Header, err error) {
	count = Count{Name: b.info.Tables[table].Name}
	sum := sha256.New()
	for part := 1; header.Name == partFile(table+1, part); part++ {
		if err := checkEntry(header, header.Name); err != nil {
			return count, nil, err
		}
		if err := b.readPart(table, &count, sum); err != nil {
			return count, nil, fmt.Errorf("table %s, row %d: %w", count.Name, count.Rows+1, err)
		}
		if header, err = b.tar.Next(); err != nil {
			return count, nil, err
		}
	}
	count.SHA256 = hex.EncodeToString(sum.Sum(nil))

	return count, header, nil
}

func (b *reader) readPart(table int, count *Count, sum hash.Hash) error {
	lines := bufio.NewReaderSize(b.tar, 64*1024)
	var long bytes.Buffer
	for {
		line, err := lines.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) || long.Len() > 0 {
			if size := long.Len() + len(line); size > maxRowSize && int64(size) > b.compressed.n {
				return fmt.Errorf("the row has more than %d bytes", maxRowSize)
			}
			long.Write(line)
			line = long.Bytes()
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(line) == 0:
			return nil
		case errors.Is(err, io.EOF):
			return errors.New("the row has no end")
		case err != nil:
			return err
		}

		sum.Write(line)
		count.Bytes += int64(len(line))
		if b.visit.row != nil {
			if err := b.visit.row(table, line[:len(line)-1]); err != nil {
				return visitError{err}
			}
		}
		count.Rows++
		long.Reset()
	}
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(data []byte) (int, error) {
	n, err := c.r.Read(data)
	c.n += int64(n)

	return n, err
}

// limitedReader stops when the content is much larger than the compressed data.
type limitedReader struct {
	r          io.Reader
	compressed *countingReader
	n          int64
}

func (l *limitedReader) Read(data []byte) (int, error) {
	n, err := l.r.Read(data)
	l.n += int64(n)
	if tooDense := expansion(l.compressed.n, l.n); tooDense != nil {
		return n, tooDense
	}

	return n, err
}

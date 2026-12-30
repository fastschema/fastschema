package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"time"
)

// writer writes the files of a backup in their order.
type writer struct {
	encrypted  io.WriteCloser
	compressed *countingWriter
	gzip       *gzip.Writer
	content    *countingWriter // the tar file, which goes to gzip
	tar        *tar.Writer
	createdAt  time.Time

	info     *Info
	manifest Manifest
	table    int // the number of the current one
	parts    int // of the current table
	lines    bytes.Buffer
	sum      hash.Hash
}

func newWriter(w io.Writer, passphrase string, factor int, info *Info) (*writer, error) {
	encrypted, err := encrypt(w, passphrase, factor)
	if err != nil {
		return nil, err
	}

	b := &writer{encrypted: encrypted, compressed: &countingWriter{w: encrypted}, createdAt: info.CreatedAt, info: info, table: -1}
	b.gzip = gzip.NewWriter(b.compressed)
	b.content = &countingWriter{w: b.gzip}
	b.tar = tar.NewWriter(b.content)

	content, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return nil, err
	}
	if _, err := parseInfo(content); err != nil {
		return nil, err // The reader would refuse it, too.
	}
	sum := sha256.Sum256(content)
	b.manifest.InfoSHA256 = hex.EncodeToString(sum[:])

	return b, b.addJSON(infoFile, content)
}

func (b *writer) addJSON(name string, content []byte) error {
	if len(content) > maxInfoSize {
		return fmt.Errorf("%s has %d bytes, the limit is %d", name, len(content), maxInfoSize)
	}

	return b.add(name, content, len(content) > maxDenseInfo)
}

// add writes a file. Where the reader would refuse a content that is compressed too well, the
// file gets a gzip member of its own without compression. Programs read the members as one.
func (b *writer) add(name string, content []byte, store bool) error {
	after := b.content.n + int64(len(content)) + maxTarPadding
	store = store || len(content) > maxRowSize || expansion(b.compressed.n, after) != nil
	if store {
		if err := b.nextMember(gzip.NoCompression); err != nil {
			return err
		}
	}
	if err := b.tar.WriteHeader(&tar.Header{
		Name: name, Mode: 0600, Size: int64(len(content)), ModTime: b.createdAt.Truncate(time.Second), Format: tar.FormatUSTAR,
	}); err != nil {
		return err
	}
	if _, err := b.tar.Write(content); err != nil || !store {
		return err
	}
	if err := b.tar.Flush(); err != nil {
		return err
	}

	return b.nextMember(gzip.DefaultCompression)
}

func (b *writer) nextMember(level int) (err error) {
	if err := b.gzip.Close(); err != nil {
		return err
	}
	b.gzip, err = gzip.NewWriterLevel(b.compressed, level)
	b.content.w = b.gzip

	return err
}

// nextTable begins the next table of the info.
func (b *writer) nextTable() error {
	if err := b.endTable(); err != nil {
		return err
	}
	b.table++
	b.parts, b.sum = 0, sha256.New()
	b.manifest.Tables = append(b.manifest.Tables, Count{Name: b.info.Tables[b.table].Name})

	return nil
}

// addRow adds a line, which ends with a line feed.
func (b *writer) addRow(line []byte) error {
	count := &b.manifest.Tables[b.table]
	count.Rows++
	count.Bytes += int64(len(line))
	b.sum.Write(line)
	b.lines.Write(line)
	if b.lines.Len() < partSize {
		return nil
	}

	return b.endPart()
}

func (b *writer) endPart() error {
	if b.lines.Len() == 0 {
		return nil
	}
	b.parts++
	err := b.add(partFile(b.table+1, b.parts), b.lines.Bytes(), false)
	if b.lines.Cap() > 4*partSize {
		b.lines = bytes.Buffer{} // of a very large row
	}
	b.lines.Reset()

	return err
}

func (b *writer) endTable() error {
	if b.table < 0 {
		return nil
	}
	b.manifest.Tables[b.table].SHA256 = hex.EncodeToString(b.sum.Sum(nil))

	return b.endPart()
}

// close completes the backup. Without it, the file cannot be read.
func (b *writer) close() (*Manifest, error) {
	if err := b.endTable(); err != nil {
		return nil, err
	}
	content, err := json.MarshalIndent(b.manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := b.addJSON(manifestFile, content); err != nil {
		return nil, err
	}
	for _, closer := range []io.Closer{b.tar, b.gzip, b.encrypted} {
		if err := closer.Close(); err != nil {
			return nil, err
		}
	}

	return &b.manifest, nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(data []byte) (int, error) {
	n, err := c.w.Write(data)
	c.n += int64(n)

	return n, err
}

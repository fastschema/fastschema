package backup

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"

	"filippo.io/age"
)

// The encryption is the format of https://age-encryption.org/v1 with a passphrase, so that
// other programs can open a backup, too.

const (
	// workFactor is the logarithm of the cost of scrypt. It needs 128 MiB for a moment.
	workFactor = 17
	// maxWorkFactor needs 1 GiB. A file could ask for much more.
	maxWorkFactor = 20
	// maxHeaderSize is much more than the header for a passphrase needs.
	maxHeaderSize = 1024
)

var (
	// ErrPassphrase is the error for a wrong passphrase.
	ErrPassphrase = errors.New("the passphrase is wrong")

	errNotEncrypted = errors.New("the file is not a backup that is encrypted with a passphrase")
	errChanged      = errors.New("the file is damaged, incomplete or was changed")
)

// encrypt returns a writer that encrypts for w. The file is only complete after Close, which
// does not close w.
func encrypt(w io.Writer, passphrase string, factor int) (io.WriteCloser, error) {
	recipient, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		return nil, err
	}
	recipient.SetWorkFactor(factor)

	return age.Encrypt(w, recipient)
}

// decrypt returns a reader for the content. Data that it returns is authentic, but only
// io.EOF says that the file is complete.
func decrypt(r io.Reader, passphrase string) (io.Reader, error) {
	// The module has no limit for the length of a line in the header.
	file := bufio.NewReaderSize(r, 64*1024)
	header, err := file.Peek(maxHeaderSize)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if !bytes.HasPrefix(header, []byte("age-encryption.org/v1\n-> scrypt ")) || !bytes.Contains(header, []byte("\n--- ")) {
		return nil, errNotEncrypted
	}

	identity, err := age.NewScryptIdentity(passphrase)
	if err != nil {
		return nil, err
	}
	identity.SetMaxWorkFactor(maxWorkFactor)
	content, err := age.Decrypt(file, identity)
	if errors.Is(err, age.ErrIncorrectIdentity) {
		return nil, ErrPassphrase
	}
	if err != nil {
		return nil, fmt.Errorf("the file cannot be decrypted: %w", err)
	}

	return decrypted{content}, nil
}

// decrypted returns errChanged for all errors but those of the disk.
type decrypted struct{ io.Reader }

func (d decrypted) Read(data []byte) (int, error) {
	n, err := d.Reader.Read(data)
	var disk *fs.PathError
	if err != nil && !errors.Is(err, io.EOF) && !errors.As(err, &disk) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = errChanged
	}

	return n, err
}

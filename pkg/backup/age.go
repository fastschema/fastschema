package backup

import (
	"bufio"
	"bytes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/scrypt"
)

// The encryption is the format of https://age-encryption.org/v1 with a passphrase, so that
// other programs can open a backup, too. The file is a header with a random key that is
// encrypted with the passphrase, and chunks whose nonces have their number and whether they
// are the last one.

const (
	ageVersion = "age-encryption.org/v1"
	ageLabel   = "age-encryption.org/v1/scrypt"

	// workFactor is the logarithm of the cost of scrypt. It needs 128 MiB for a moment.
	workFactor = 17
	// maxWorkFactor needs 1 GiB. A file could ask for much more.
	maxWorkFactor = 20

	fileKeySize = 16
	saltSize    = 16
	nonceSize   = 16
	chunkSize   = 64 * 1024
)

var (
	// ErrPassphrase is the error for a wrong passphrase.
	ErrPassphrase = errors.New("the passphrase is wrong")

	errNotEncrypted = errors.New("the file is not a backup that is encrypted with a passphrase")
	errChanged      = errors.New("the file is damaged, incomplete or was changed")

	base64Text = base64.RawStdEncoding.Strict()
)

func passphraseCipher(passphrase string, salt []byte, factor int) (cipher.AEAD, error) {
	key, err := scrypt.Key([]byte(passphrase), append([]byte(ageLabel), salt...), 1<<factor, 8, 1, chacha20poly1305.KeySize)
	if err != nil {
		return nil, err
	}

	return chacha20poly1305.New(key)
}

func headerMAC(fileKey, header []byte) ([]byte, error) {
	key, err := hkdf.Key(sha256.New, fileKey, nil, "header", sha256.Size)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(header)

	return mac.Sum(nil), nil
}

func chunkCipher(fileKey, nonce []byte) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, fileKey, nonce, "payload", chacha20poly1305.KeySize)
	if err != nil {
		return nil, err
	}

	return chacha20poly1305.New(key)
}

// chunkNonce is different for each chunk and for the last one, so that chunks cannot be
// reordered, removed or added.
func chunkNonce(number uint64, last bool) []byte {
	nonce := make([]byte, chacha20poly1305.NonceSize)
	binary.BigEndian.PutUint64(nonce[3:11], number)
	if last {
		nonce[11] = 1
	}

	return nonce
}

// encrypt returns a writer that encrypts for w. The file is only complete after Close, which
// does not close w.
func encrypt(w io.Writer, passphrase string, factor int) (io.WriteCloser, error) {
	random := make([]byte, fileKeySize+saltSize+nonceSize)
	if _, err := rand.Read(random); err != nil {
		return nil, err
	}
	fileKey, salt, nonce := random[:fileKeySize], random[fileKeySize:fileKeySize+saltSize], random[fileKeySize+saltSize:]

	wrap, err := passphraseCipher(passphrase, salt, factor)
	if err != nil {
		return nil, err
	}
	wrapped := wrap.Seal(nil, make([]byte, wrap.NonceSize()), fileKey, nil)
	header := fmt.Sprintf("%s\n-> scrypt %s %d\n%s\n---",
		ageVersion, base64Text.EncodeToString(salt), factor, base64Text.EncodeToString(wrapped))
	mac, err := headerMAC(fileKey, []byte(header))
	if err != nil {
		return nil, err
	}
	aead, err := chunkCipher(fileKey, nonce)
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(w, header+" "+base64Text.EncodeToString(mac)+"\n"+string(nonce)); err != nil {
		return nil, err
	}

	return &encrypter{w: w, aead: aead, chunk: make([]byte, 0, chunkSize+aead.Overhead())}, nil
}

type encrypter struct {
	w      io.Writer
	aead   cipher.AEAD
	chunk  []byte
	number uint64
}

func (e *encrypter) Write(data []byte) (written int, err error) {
	for len(data) > 0 {
		// A full chunk waits for more data, because the last one is marked.
		if len(e.chunk) == chunkSize {
			if err := e.flush(false); err != nil {
				return written, err
			}
		}
		n := min(len(data), chunkSize-len(e.chunk))
		e.chunk = append(e.chunk, data[:n]...)
		data, written = data[n:], written+n
	}

	return written, nil
}

func (e *encrypter) Close() error { return e.flush(true) }

func (e *encrypter) flush(last bool) error {
	_, err := e.w.Write(e.aead.Seal(e.chunk[:0], chunkNonce(e.number, last), e.chunk, nil))
	e.chunk = e.chunk[:0]
	e.number++

	return err
}

// decrypt returns a reader for the content. Data that it returns is authentic, but only
// io.EOF says that the file is complete.
func decrypt(r io.Reader, passphrase string) (io.Reader, error) {
	reader := bufio.NewReaderSize(r, chunkSize+chacha20poly1305.Overhead+1)
	var header bytes.Buffer
	line := func() (string, error) {
		// The buffer limits the length of a line.
		text, err := reader.ReadSlice('\n')
		if err != nil {
			return "", errNotEncrypted
		}
		return strings.TrimSuffix(string(text), "\n"), nil
	}

	var lines [4]string
	for i := range lines {
		text, err := line()
		if err != nil {
			return nil, err
		}
		if i == 0 && text != ageVersion {
			return nil, errNotEncrypted
		}
		lines[i] = text
		if i < 3 {
			header.WriteString(text + "\n")
		}
	}
	header.WriteString("---")

	recipient := strings.Split(lines[1], " ")
	macText, isEnd := strings.CutPrefix(lines[3], "--- ")
	if len(recipient) != 4 || recipient[0] != "->" || recipient[1] != "scrypt" || !isEnd {
		return nil, errNotEncrypted
	}
	salt, errSalt := base64Text.DecodeString(recipient[2])
	factor, errFactor := strconv.Atoi(recipient[3])
	wrapped, errKey := base64Text.DecodeString(lines[2])
	mac, errMAC := base64Text.DecodeString(macText)
	if err := errors.Join(errSalt, errFactor, errKey, errMAC); err != nil || len(salt) != saltSize ||
		len(wrapped) != fileKeySize+chacha20poly1305.Overhead || factor < 1 {
		return nil, errNotEncrypted
	}
	if factor > maxWorkFactor {
		return nil, fmt.Errorf("the file needs too much memory to check the passphrase (work factor %d, the limit is %d)", factor, maxWorkFactor)
	}

	wrap, err := passphraseCipher(passphrase, salt, factor)
	if err != nil {
		return nil, err
	}
	fileKey, err := wrap.Open(nil, make([]byte, wrap.NonceSize()), wrapped, nil)
	if err != nil {
		return nil, ErrPassphrase
	}
	if expected, err := headerMAC(fileKey, header.Bytes()); err != nil || !hmac.Equal(mac, expected) {
		return nil, errChanged
	}

	nonce := make([]byte, nonceSize)
	if _, err := io.ReadFull(reader, nonce); err != nil {
		return nil, errChanged
	}
	aead, err := chunkCipher(fileKey, nonce)
	if err != nil {
		return nil, err
	}

	return &decrypter{r: reader, aead: aead, sealed: make([]byte, chunkSize+aead.Overhead())}, nil
}

type decrypter struct {
	r      *bufio.Reader
	aead   cipher.AEAD
	sealed []byte
	plain  []byte // the rest of the last chunk
	number uint64
	err    error
}

func (d *decrypter) Read(data []byte) (int, error) {
	for len(d.plain) == 0 && d.err == nil {
		d.plain, d.err = d.next()
	}
	if len(d.plain) == 0 {
		return 0, d.err
	}
	n := copy(data, d.plain)
	d.plain = d.plain[n:]

	return n, nil
}

// next returns io.EOF together with the last chunk.
func (d *decrypter) next() ([]byte, error) {
	n, err := io.ReadFull(d.r, d.sealed)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		if errors.Is(err, io.EOF) {
			err = errChanged // the last chunk is missing
		}
		return nil, err
	}
	_, err = d.r.Peek(1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	last := err != nil

	plain, err := d.aead.Open(d.sealed[:0], chunkNonce(d.number, last), d.sealed[:n], nil)
	if err != nil || last && len(plain) == 0 && d.number > 0 {
		return nil, errChanged
	}
	d.number++
	if last {
		return plain, io.EOF
	}

	return plain, nil
}

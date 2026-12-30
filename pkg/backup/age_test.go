package backup

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// foreignFile was written by the reference implementation of the format.
const foreignFile = "YWdlLWVuY3J5cHRpb24ub3JnL3YxCi0+IHNjcnlwdCBKM1pOeHpBWUpxWnRNbVN4K1I0N0dnIDEwCmlqUHp2YStCWER2TWlPTFNiTmZJd0tXbEw5dHZIWCtodm9tODVxTXRyVjQKLS0tIHFXbXE4NXFkeWoyM000dzJteEF3alhyTEJDa2haeTMwVXNLbi82bFZUalUKbbL9JKxp969cc+Ko1GeQlCUKhp9luNrFLtyvDWjHsuOWh5Xv9wgvd/ZU6pBfbOw2acOfrs/xamhiMvMgY9/3hg=="

const testPassphrase = "correct horse battery"

func encryptForTest(t *testing.T, plain []byte) []byte {
	t.Helper()
	file := &bytes.Buffer{}
	w, err := encrypt(file, testPassphrase, 10)
	require.NoError(t, err)
	_, err = w.Write(plain)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	return file.Bytes()
}

func decryptForTest(file []byte, passphrase string) ([]byte, error) {
	r, err := decrypt(bytes.NewReader(file), passphrase)
	if err != nil {
		return nil, err
	}

	return io.ReadAll(r)
}

func TestDecryptForeignFile(t *testing.T) {
	file, err := base64.StdEncoding.DecodeString(foreignFile)
	require.NoError(t, err)
	plain, err := decryptForTest(file, testPassphrase)
	require.NoError(t, err)
	assert.Equal(t, "hello from age, text of 3 blocks", string(plain))
}

func TestEncryptSizes(t *testing.T) {
	for _, size := range []int{0, 1, chunkSize - 1, chunkSize, chunkSize + 1, 3 * chunkSize} {
		plain := bytes.Repeat([]byte("x"), size)
		got, err := decryptForTest(encryptForTest(t, plain), testPassphrase)
		require.NoError(t, err, size)
		assert.Equal(t, len(plain), len(got))
		assert.True(t, bytes.Equal(plain, got))
	}
}

func TestDecryptRefusesOtherPassphrase(t *testing.T) {
	_, err := decryptForTest(encryptForTest(t, []byte("secret")), "another passphrase")
	assert.ErrorIs(t, err, ErrPassphrase)
}

func TestDecryptRefusesChangedFiles(t *testing.T) {
	plain := bytes.Repeat([]byte("0123456789abcdef"), 3*chunkSize/16)
	file := encryptForTest(t, plain)
	const sealed = chunkSize + 16
	body := len(file) - 3*sealed

	change := func(edit func(file []byte) []byte) []byte { return edit(bytes.Clone(file)) }
	files := map[string][]byte{
		"a changed byte":         change(func(f []byte) []byte { f[body+100] ^= 1; return f }),
		"shortened":              file[:len(file)-10],
		"without the last chunk": file[:body+2*sealed],
		"only the header":        file[:body],
		"reordered": change(func(f []byte) []byte {
			first := bytes.Clone(f[body : body+sealed])
			copy(f[body:], f[body+sealed:body+2*sealed])
			copy(f[body+sealed:], first)
			return f
		}),
		"a chunk removed": append(bytes.Clone(file[:body]), file[body+sealed:]...),
		"more data":       append(bytes.Clone(file), 1, 2, 3),
		"a changed header": change(func(f []byte) []byte {
			at := bytes.Index(f, []byte("--- ")) + 5
			f[at] ^= 1
			return f
		}),
	}
	for name, changed := range files {
		t.Run(name, func(t *testing.T) {
			_, err := decryptForTest(changed, testPassphrase)
			require.Error(t, err)
			assert.False(t, errors.Is(err, ErrPassphrase), err)
		})
	}
}

func TestDecryptRefusesOtherFiles(t *testing.T) {
	for name, file := range map[string]string{
		"empty":          "",
		"text":           "hello\n",
		"without an end": strings.Repeat("x", 100_000),
		"another key":    "age-encryption.org/v1\n-> X25519 abc\nabc\n--- abc\n",
		"too much work":  "age-encryption.org/v1\n-> scrypt iaS39ZOV+wQUYalmrZQg7A 30\ne1uZooQTxAGmt5bdPNPSX5fty7nXBtzh/NxDYYQ8UR0\n--- 1BJVQ/pNWSFeaRJC/jvu0mkT+kUEWs7y9zbQpGlT8n0\n",
		"no work factor": "age-encryption.org/v1\n-> scrypt iaS39ZOV+wQUYalmrZQg7A 0\ne1uZooQTxAGmt5bdPNPSX5fty7nXBtzh/NxDYYQ8UR0\n--- 1BJVQ/pNWSFeaRJC/jvu0mkT+kUEWs7y9zbQpGlT8n0\n",
		"a negative one": "age-encryption.org/v1\n-> scrypt iaS39ZOV+wQUYalmrZQg7A -5\ne1uZooQTxAGmt5bdPNPSX5fty7nXBtzh/NxDYYQ8UR0\n--- 1BJVQ/pNWSFeaRJC/jvu0mkT+kUEWs7y9zbQpGlT8n0\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := decryptForTest([]byte(file), testPassphrase)
			assert.Error(t, err)
		})
	}
}

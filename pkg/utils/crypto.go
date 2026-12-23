package utils

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/argon2"
)

// Random string generation
// source: https://stackoverflow.com/a/35615565/2422005
const (
	letterBytes   = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ" // 52 possibilities
	letterIdxBits = 6                                                      // 6 bits to represent 64 possibilities / indexes
	letterIdxMask = 1<<letterIdxBits - 1                                   // All 1-bits, as many as letterIdxBits
)

// SecureRandomBytes returns the requested number of bytes using crypto/rand
func SecureRandomBytes(length int) ([]byte, error) {
	var randomBytes = make([]byte, length)
	_, err := rand.Read(randomBytes)
	if err != nil {
		return nil, err
	}
	return randomBytes, nil
}

func RandomString(length int) string {
	result := make([]byte, 0, max(length, 0))
	for len(result) < length {
		// About one of five bytes is not a letter. crypto/rand never returns an error.
		randomBytes, _ := SecureRandomBytes((length-len(result))*4/3 + 1)
		for _, b := range randomBytes {
			if idx := int(b & letterIdxMask); idx < len(letterBytes) && len(result) < length {
				result = append(result, letterBytes[idx])
			}
		}
	}

	return string(result)
}

// hashSlots limits how many hashes are computed at the same time. Every one needs
// 64 MB and 4 threads, so that many logins at once could use up the memory. More
// of them would not finish earlier.
var hashSlots = make(chan struct{}, max(2, runtime.GOMAXPROCS(0)/4))

func argon2Key(input string, salt []byte, cfg *HashConfig) []byte {
	hashSlots <- struct{}{}
	defer func() { <-hashSlots }()

	return argon2.IDKey([]byte(input), salt, cfg.Iterations, cfg.Memory, cfg.Threads, cfg.KeyLen)
}

type HashConfig struct {
	Iterations uint32
	Memory     uint32
	KeyLen     uint32
	Threads    uint8
}

func GenerateHash(input string) (string, error) {
	if input == "" {
		return "", errors.New("hash: input cannot be empty")
	}

	salt := make([]byte, 16)
	cfg := &HashConfig{
		Iterations: 3,
		Memory:     64 * 1024,
		Threads:    4,
		KeyLen:     32,
	}

	if _, err := rand.Read(salt); err != nil {
		return "", err
	}

	hash := argon2Key(input, salt, cfg)
	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Hash := base64.RawStdEncoding.EncodeToString(hash)
	format := "$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s"
	full := fmt.Sprintf(format, argon2.Version, cfg.Memory, cfg.Iterations, cfg.Threads, b64Salt, b64Hash)

	return full, nil
}

func CheckHash(input, hash string) error {
	var err error
	var salt []byte
	var decodedHash []byte
	parts := strings.Split(hash, "$")
	cfg := &HashConfig{}

	if len(parts) != 6 {
		return errors.New("invalid hash")
	}

	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &cfg.Memory, &cfg.Iterations, &cfg.Threads); err != nil {
		return err
	}

	if salt, err = base64.RawStdEncoding.DecodeString(parts[4]); err != nil {
		return err
	}

	if decodedHash, err = base64.RawStdEncoding.DecodeString(parts[5]); err != nil {
		return err
	}

	// An empty hash is equal to the empty key of any input.
	if len(decodedHash) == 0 {
		return errors.New("invalid hash")
	}

	cfg.KeyLen = uint32(len(decodedHash))
	comparisonHash := argon2Key(input, salt, cfg)
	valid := subtle.ConstantTimeCompare(decodedHash, comparisonHash) == 1

	if !valid {
		return errors.New("invalid hash")
	}

	return nil
}

func Encrypt(stringToEncrypt string, key string) (string, error) {
	plaintext := []byte(stringToEncrypt)
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		return "", err
	}

	aesGCM, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}

	nonce := make([]byte, aesGCM.NonceSize())
	if _, err = io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}

	ciphertext := aesGCM.Seal(nonce, nonce, plaintext, nil)
	return hex.EncodeToString(ciphertext), nil
}

func Decrypt(encryptedString string, key string) (string, error) {
	enc, err := hex.DecodeString(encryptedString)

	if err != nil {
		return "", err
	}

	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		return "", err
	}

	aesGCM, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}

	if len(enc) < aesGCM.NonceSize() {
		return "", errors.New("ciphertext too short")
	}

	nonceSize := aesGCM.NonceSize()
	nonce, ciphertext := enc[:nonceSize], enc[nonceSize:]

	plaintext, err := aesGCM.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", err
	}

	return string(plaintext), nil
}

// TokenPurpose is the action a confirmation token was created for.
type TokenPurpose string

const (
	TokenPurposeActivation TokenPurpose = "activation"
	TokenPurposeRecovery   TokenPurpose = "recovery"
)

type ConfirmationData struct {
	UserID uuid.UUID `json:"user_id"`
	Exp    int64     `json:"exp"`
	// Purpose is empty for tokens created by CreateConfirmationToken.
	Purpose TokenPurpose `json:"purpose,omitempty"`
}

// ConfirmationTokenLifetime is how long the links in emails are valid.
const ConfirmationTokenLifetime = 24 * time.Hour

// CreateConfirmationToken creates a token that is not bound to a purpose.
// The activation and recovery endpoints do not accept it: use CreatePurposeToken.
func CreateConfirmationToken(
	userID uuid.UUID,
	key string,
	expiresAt ...time.Time,
) (string, error) {
	return CreatePurposeToken(userID, "", key, expiresAt...)
}

// CreatePurposeToken creates a confirmation token for the given purpose.
// It expires after 24 hours unless expiresAt is given.
func CreatePurposeToken(
	userID uuid.UUID,
	purpose TokenPurpose,
	key string,
	expiresAt ...time.Time,
) (string, error) {
	var exp time.Time
	if len(expiresAt) == 0 {
		exp = time.Now().Add(ConfirmationTokenLifetime)
	} else {
		exp = expiresAt[0]
	}

	data := fmt.Sprintf("%s_%d", userID.String(), exp.UnixMicro())
	if purpose != "" {
		data += "_" + string(purpose)
	}

	return Encrypt(data, key)
}

func ParseConfirmationToken(token, key string) (*ConfirmationData, error) {
	decryptedData, err := Decrypt(token, key)
	if err != nil {
		return nil, errors.New("invalid token")
	}

	// userID_exp or userID_exp_purpose
	parts := strings.Split(decryptedData, "_")
	if len(parts) != 2 && len(parts) != 3 {
		return nil, errors.New("invalid token")
	}

	var purpose TokenPurpose
	if len(parts) == 3 {
		if parts[2] == "" {
			return nil, errors.New("invalid token")
		}
		purpose = TokenPurpose(parts[2])
	}

	userID, err := uuid.Parse(parts[0])
	if err != nil {
		return nil, errors.New("invalid token")
	}

	expTime, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return nil, errors.New("invalid token")
	}

	return &ConfirmationData{
		UserID:  userID,
		Exp:     expTime,
		Purpose: purpose,
	}, nil
}

package admin

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const MaxPasswordBytes = 1024

const (
	passwordMemory  = 64 * 1024 // KiB
	passwordPasses  = 3
	passwordThreads = 4
)

func ValidateUsername(username string) error {
	if username == "" || len(username) > 128 || !utf8.ValidString(username) ||
		strings.TrimSpace(username) != username || strings.ContainsFunc(username, unicode.IsControl) {
		return errors.New("username must contain 1 to 128 UTF-8 bytes without control characters or surrounding whitespace")
	}
	return nil
}

func ValidatePassword(password []byte) error {
	if len(password) == 0 || len(password) > MaxPasswordBytes || !utf8.Valid(password) ||
		bytes.ContainsAny(password, "\x00\r\n") {
		return errors.New("password must be one UTF-8 line containing 1 to 1024 bytes")
	}
	return nil
}

func HashPassword(password []byte) (string, error) {
	if err := ValidatePassword(password); err != nil {
		return "", err
	}
	var salt [16]byte
	rand.Read(salt[:])
	hash := argon2.IDKey(password, salt[:], passwordPasses, passwordMemory, passwordThreads, 32)
	defer clear(hash)
	encoding := base64.RawStdEncoding
	return passwordHashPrefix() + encoding.EncodeToString(salt[:]) + "$" + encoding.EncodeToString(hash), nil
}

func ValidPasswordHash(verifier string) bool {
	encoded, ok := strings.CutPrefix(verifier, passwordHashPrefix())
	if !ok || len(encoded) != 66 {
		return false
	}
	encodedSalt, encodedHash, ok := strings.Cut(encoded, "$")
	if !ok {
		return false
	}
	encoding := base64.RawStdEncoding.Strict()
	salt, saltErr := encoding.DecodeString(encodedSalt)
	hash, hashErr := encoding.DecodeString(encodedHash)
	defer clear(hash)
	return saltErr == nil && hashErr == nil && len(salt) == 16 && len(hash) == 32
}

func passwordHashPrefix() string {
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$", argon2.Version, passwordMemory, passwordPasses, passwordThreads)
}

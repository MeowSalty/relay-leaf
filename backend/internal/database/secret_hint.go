package database

import (
	"crypto/sha256"
	"encoding/hex"
)

// SecretHint returns a non-reversible masked preview of secret material sized
// by Unicode rune length:
//   - < 12 runes: "" (omitted)
//   - 12..19 runes: first 2 + "..." + last 2
//   - 20..27 runes: first 4 + "..." + last 4
//   - >= 28 runes: first 6 + "..." + last 4
func SecretHint(material string) string {
	runes := []rune(material)
	n := len(runes)
	switch {
	case n < 12:
		return ""
	case n <= 19:
		return string(runes[:2]) + "..." + string(runes[n-2:])
	case n <= 27:
		return string(runes[:4]) + "..." + string(runes[n-4:])
	default:
		return string(runes[:6]) + "..." + string(runes[n-4:])
	}
}

// SecretFingerprint returns a truncated lowercase hex SHA-256 fingerprint of
// the UTF-8 material bytes ("sha256:<first 8 bytes as 16 hex chars>").
func SecretFingerprint(material string) string {
	sum := sha256.Sum256([]byte(material))
	return "sha256:" + hex.EncodeToString(sum[:8])
}

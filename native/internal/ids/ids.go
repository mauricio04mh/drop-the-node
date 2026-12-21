// Package ids names every object by the SHA-256 of its bytes (principle P2).
package ids

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
)

// Of returns the identifier of data: its SHA-256 as 64 lowercase hex characters.
func Of(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Valid reports whether s has the shape of an identifier.
func Valid(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// Require returns nil if s is a valid identifier and Invalid otherwise.
func Require(s string) error {
	if !Valid(s) {
		return dtnerr.Invalid("not a SHA-256 identifier: %q", s)
	}
	return nil
}

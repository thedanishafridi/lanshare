package model

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
)

// NewUUID generates a random RFC 4122 version 4 UUID using crypto/rand.
func NewUUID() (string, error) {
	return newUUIDFromReader(rand.Reader)
}

func newUUIDFromReader(r io.Reader) (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return "", fmt.Errorf("read random bytes for uuid: %w", err)
	}
	// RFC 4122 Section 4.4: version 4 (0100) and variant 1 (10xx).
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80

	var dst [36]byte
	hex.Encode(dst[0:8], b[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], b[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], b[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], b[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], b[10:16])

	return string(dst[:]), nil
}

// MustNewUUID generates a v4 UUID and panics if the OS CSPRNG fails.
func MustNewUUID() string {
	id, err := NewUUID()
	if err != nil {
		panic(err)
	}
	return id
}

// IsValidUUIDv4 reports whether s is a canonical lowercase RFC 4122 v4 UUID.
func IsValidUUIDv4(s string) bool {
	if len(s) != 36 {
		return false
	}
	if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	// Version nibble must be '4'.
	if s[14] != '4' {
		return false
	}
	// Variant nibble must be one of 8, 9, a, b.
	switch s[19] {
	case '8', '9', 'a', 'b':
	default:
		return false
	}
	for i := 0; i < len(s); i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

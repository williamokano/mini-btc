package core

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// Hash is a double SHA-256 digest (as in Bitcoin). We treat the 32 bytes as a
// big-endian integer when comparing against the difficulty target.
type Hash [32]byte

// DoubleSHA256 = SHA256(SHA256(b)). Bitcoin uses a double hash to mitigate
// SHA-256 length-extension attacks.
func DoubleSHA256(b []byte) Hash {
	first := sha256.Sum256(b)
	return sha256.Sum256(first[:])
}

func (h Hash) String() string { return hex.EncodeToString(h[:]) }
func (h Hash) IsZero() bool   { return h == Hash{} }

// Short returns the first 12 characters, for logs.
func (h Hash) Short() string { return h.String()[:12] }

func (h Hash) MarshalText() ([]byte, error) { return []byte(h.String()), nil }

func (h *Hash) UnmarshalText(b []byte) error {
	parsed, err := HashFromHex(string(b))
	if err != nil {
		return err
	}
	*h = parsed
	return nil
}

func HashFromHex(s string) (Hash, error) {
	var h Hash
	b, err := hex.DecodeString(s)
	if err != nil {
		return h, fmt.Errorf("invalid hash: %w", err)
	}
	if len(b) != len(h) {
		return h, fmt.Errorf("invalid hash: %d bytes, expected 32", len(b))
	}
	copy(h[:], b)
	return h, nil
}

// Bytes is a []byte serialized as hex in JSON (more readable than base64).
type Bytes []byte

func (b Bytes) MarshalText() ([]byte, error) { return []byte(hex.EncodeToString(b)), nil }

func (b *Bytes) UnmarshalText(t []byte) error {
	d, err := hex.DecodeString(string(t))
	if err != nil {
		return err
	}
	*b = d
	return nil
}

package core

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// Hash é um digest SHA-256 duplo (como no Bitcoin). Tratamos os 32 bytes como
// um inteiro big-endian quando comparamos com o alvo de dificuldade.
type Hash [32]byte

// DoubleSHA256 = SHA256(SHA256(b)). O Bitcoin usa hash duplo para mitigar
// ataques de extensão de comprimento do SHA-256.
func DoubleSHA256(b []byte) Hash {
	first := sha256.Sum256(b)
	return sha256.Sum256(first[:])
}

func (h Hash) String() string { return hex.EncodeToString(h[:]) }
func (h Hash) IsZero() bool   { return h == Hash{} }

// Short devolve os primeiros 12 caracteres para logs.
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
		return h, fmt.Errorf("hash inválido: %w", err)
	}
	if len(b) != len(h) {
		return h, fmt.Errorf("hash inválido: %d bytes, esperado 32", len(b))
	}
	copy(h[:], b)
	return h, nil
}

// Bytes é um []byte serializado como hex em JSON (mais legível que base64).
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

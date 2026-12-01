package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

// sealVersion is the first byte of every sealed value.
const sealVersion = 1

// ErrSealed reports a sealed value that does not open: a wrong key, a wrong
// row, or changed bytes.
var ErrSealed = errors.New("auth: sealed value does not open")

// Sealer seals values with AES-256-GCM under a key from the key file
// (docs/0008-m4-plan.md §4.3). A sealed value is
// version || key ID || nonce || ciphertext. The additional data names the
// table and the row, so a value copied to another row does not open.
type Sealer struct {
	aead   cipher.AEAD
	keyID  byte
	macKey []byte
}

// LoadKey reads a key file: 64 hex characters (32 bytes), with an optional
// trailing newline. The file must not be readable by group or others.
func LoadKey(path string) (*Sealer, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("auth: %s is readable by group or others; chmod 600 it", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(strings.TrimRight(string(raw), "\r\n"))
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("auth: %s must hold 64 hex characters (create one with: openssl rand -hex 32)", path)
	}
	return NewSealer(key)
}

// NewSealer derives the sealing key and the lookup key from a 32-byte key.
func NewSealer(key []byte) (*Sealer, error) {
	if len(key) != 32 {
		return nil, errors.New("auth: the key must be 32 bytes")
	}
	sealKey, err := hkdf.Key(sha256.New, key, nil, "atmaild seal v1", 32)
	if err != nil {
		return nil, err
	}
	macKey, err := hkdf.Key(sha256.New, key, nil, "atmaild lookup v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(sealKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	id := sha256.Sum256(sealKey)
	return &Sealer{aead: aead, keyID: id[0], macKey: macKey}, nil
}

func aad(table, row string) []byte { return []byte(table + "\x00" + row) }

// Seal encrypts plaintext for one row of one table.
func (s *Sealer) Seal(table, row string, plaintext []byte) []byte {
	out := make([]byte, 2+s.aead.NonceSize(), 2+s.aead.NonceSize()+len(plaintext)+s.aead.Overhead())
	out[0], out[1] = sealVersion, s.keyID
	_, _ = rand.Read(out[2:])
	return s.aead.Seal(out, out[2:], plaintext, aad(table, row))
}

// Open decrypts a value sealed for the same table and row.
func (s *Sealer) Open(table, row string, sealed []byte) ([]byte, error) {
	n := 2 + s.aead.NonceSize()
	if len(sealed) < n+s.aead.Overhead() || sealed[0] != sealVersion || sealed[1] != s.keyID {
		return nil, ErrSealed
	}
	out, err := s.aead.Open(nil, sealed[2:n], sealed[n:], aad(table, row))
	if err != nil {
		return nil, ErrSealed
	}
	return out, nil
}

// MAC is a keyed hash for looking up a secret without storing it in clear.
func (s *Sealer) MAC(secret []byte) []byte {
	m := hmac.New(sha256.New, s.macKey)
	m.Write(secret)
	return m.Sum(nil)
}

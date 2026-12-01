// Package kem derives the per-request secret that keys a Spaces MAC, as
// @atproto/space kem.ts defines it.
//
// The scheme is HPKE (RFC 9180) in base mode with DHKEM(P-256, HKDF-SHA256),
// HKDF-SHA256, and the export-only AEAD. The info is "atproto-mac", the
// exporter context is empty, and the export is 32 bytes. The reader's
// ephemeral public key (HPKE's enc) travels as a P-256 did:key, the key share.
package kem

import (
	"crypto/ecdh"
	"crypto/hpke"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
)

// SecretSize is the length of the shared secret.
const SecretSize = 32

var info = []byte("atproto-mac")

// Errors for keys that cannot take part in the exchange.
var (
	ErrInvalidKey = errors.New("kem: invalid KEM key")
	ErrNotP256    = errors.New("kem: KEM key must be a P-256 did:key")
)

// Encapsulation is the reader's side of one exchange.
type Encapsulation struct {
	// KeyShare is the ephemeral public key as a did:key. It goes in the keyid
	// of the MAC request.
	KeyShare string
	// SharedSecret keys the MAC on the response.
	SharedSecret []byte
}

// Encapsulate derives a shared secret against the author's #atproto_kem key,
// a P-256 did:key. Each call uses a fresh ephemeral key, so use one per
// request.
func Encapsulate(authorKEMKey string) (Encapsulation, error) {
	pub, err := publicKey(authorKEMKey)
	if err != nil {
		return Encapsulation{}, err
	}
	pk, err := hpke.NewDHKEMPublicKey(pub)
	if err != nil {
		return Encapsulation{}, fmt.Errorf("%w: %w", ErrInvalidKey, err)
	}
	enc, sender, err := hpke.NewSender(pk, hpke.HKDFSHA256(), hpke.ExportOnly(), info)
	if err != nil {
		return Encapsulation{}, fmt.Errorf("kem: %w", err)
	}
	share, err := atcrypto.ParsePublicUncompressedBytesP256(enc)
	if err != nil {
		return Encapsulation{}, fmt.Errorf("kem: key share: %w", err)
	}
	secret, err := sender.Export("", SecretSize)
	if err != nil {
		return Encapsulation{}, fmt.Errorf("kem: %w", err)
	}
	return Encapsulation{KeyShare: share.DIDKey(), SharedSecret: secret}, nil
}

// Decapsulate derives the shared secret for keyShare with the author's KEM
// private key. It is the repo host's side; tests and fake hosts use it.
func Decapsulate(authorKEMKey *ecdh.PrivateKey, keyShare string) ([]byte, error) {
	if authorKEMKey == nil || authorKEMKey.Curve() != ecdh.P256() {
		return nil, ErrNotP256
	}
	enc, err := publicKey(keyShare)
	if err != nil {
		return nil, err
	}
	k, err := hpke.NewDHKEMPrivateKey(authorKEMKey)
	if err != nil {
		return nil, fmt.Errorf("kem: %w", err)
	}
	r, err := hpke.NewRecipient(enc.Bytes(), k, hpke.HKDFSHA256(), hpke.ExportOnly(), info)
	if err != nil {
		return nil, fmt.Errorf("kem: %w", err)
	}
	return r.Export("", SecretSize)
}

// publicKey parses a P-256 did:key.
func publicKey(didKey string) (*ecdh.PublicKey, error) {
	parsed, err := atcrypto.ParsePublicDIDKey(didKey)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidKey, err)
	}
	p256, ok := parsed.(*atcrypto.PublicKeyP256)
	if !ok {
		return nil, ErrNotP256
	}
	pub, err := ecdh.P256().NewPublicKey(p256.UncompressedBytes())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidKey, err)
	}
	return pub, nil
}

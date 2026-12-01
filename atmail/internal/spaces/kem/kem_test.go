package kem

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atcrypto"

	"github.com/shindakun/atmail.network/internal/conformance"
)

type kemCase struct {
	Name                string `json:"name"`
	RecipientPrivateKey string `json:"recipientPrivateKey"`
	RecipientKey        string `json:"recipientKey"`
	EphemeralPrivateKey string `json:"ephemeralPrivateKey"`
	KeyShare            string `json:"keyShare"`
	Enc                 string `json:"enc"`
	Expect              struct {
		OK           bool   `json:"ok"`
		SharedSecret string `json:"sharedSecret"`
		Message      string `json:"message"`
	} `json:"expect"`
}

func loadCases(t *testing.T) []kemCase {
	t.Helper()
	b, err := conformance.Read("spaces/kem.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []kemCase `json:"cases"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no kem vectors")
	}
	return file.Cases
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func privateKey(t *testing.T, hexKey string) *ecdh.PrivateKey {
	t.Helper()
	k, err := ecdh.P256().NewPrivateKey(mustHex(t, hexKey))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func didKeyOf(t *testing.T, hexKey string) string {
	t.Helper()
	k, err := atcrypto.ParsePrivateBytesP256(mustHex(t, hexKey))
	if err != nil {
		t.Fatal(err)
	}
	pub, err := k.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	return pub.DIDKey()
}

// The upstream known answer (kem.test.ts:65-79): enc and skRm from the HPKE
// test vectors, info "atproto-mac".
func TestUpstreamKnownAnswer(t *testing.T) {
	enc := mustHex(t, "04d804370b7e24b94749eb1dc8df6d4d4a5d75f9effad01739ebcad5c54a40d57aaa8b4190fc124dbde2e4f1e1d1b012a3bc4038157dc29b55533a932306d8d38d")
	share, err := atcrypto.ParsePublicUncompressedBytesP256(enc)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decapsulate(privateKey(t, "62c3868357a464f8461d03aa0182c7cebcde841036aea7230ddc7339f1088346"), share.DIDKey())
	if err != nil {
		t.Fatal(err)
	}
	if want := "2060e0558d1b34c10086bc137f849bb79ba59fcdc30544418e35c9cd301f0d0d"; hex.EncodeToString(got) != want {
		t.Fatalf("secret %x, want %s", got, want)
	}
}

func TestVectors(t *testing.T) {
	for _, c := range loadCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			recipient := privateKey(t, c.RecipientPrivateKey)
			if got := didKeyOf(t, c.RecipientPrivateKey); got != c.RecipientKey {
				t.Fatalf("recipient did:key %s, want %s", got, c.RecipientKey)
			}
			secret, err := Decapsulate(recipient, c.KeyShare)
			if !c.Expect.OK {
				want := ErrInvalidKey
				if c.Expect.Message == "KEM key must be a P-256 did:key" {
					want = ErrNotP256
				}
				if !errors.Is(err, want) {
					t.Fatalf("got %v, want %v (upstream: %s)", err, want, c.Expect.Message)
				}
				if _, err := Encapsulate(c.KeyShare); !errors.Is(err, want) {
					t.Fatalf("Encapsulate: got %v, want %v", err, want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if hex.EncodeToString(secret) != c.Expect.SharedSecret {
				t.Fatalf("secret %x, want %s", secret, c.Expect.SharedSecret)
			}
			// The key share is the compressed did:key form of enc.
			pub, err := publicKey(c.KeyShare)
			if err != nil {
				t.Fatal(err)
			}
			if hex.EncodeToString(pub.Bytes()) != c.Enc {
				t.Fatalf("enc %x, want %s", pub.Bytes(), c.Enc)
			}
			if c.EphemeralPrivateKey != "" {
				if got := didKeyOf(t, c.EphemeralPrivateKey); got != c.KeyShare {
					t.Fatalf("ephemeral did:key %s, want %s", got, c.KeyShare)
				}
			}
			// A fresh encapsulation to the same recipient decapsulates too.
			e, err := Encapsulate(c.RecipientKey)
			if err != nil {
				t.Fatal(err)
			}
			back, err := Decapsulate(recipient, e.KeyShare)
			if err != nil || !bytes.Equal(back, e.SharedSecret) {
				t.Fatalf("round trip: %x, %v; want %x", back, err, e.SharedSecret)
			}
		})
	}
}

func TestFreshKeyShares(t *testing.T) {
	k, err := atcrypto.GeneratePrivateKeyP256()
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := k.PublicKey()
	a, err := Encapsulate(pub.DIDKey())
	if err != nil {
		t.Fatal(err)
	}
	b, err := Encapsulate(pub.DIDKey())
	if err != nil {
		t.Fatal(err)
	}
	if a.KeyShare == b.KeyShare || bytes.Equal(a.SharedSecret, b.SharedSecret) {
		t.Fatal("two encapsulations share a key share or secret")
	}
	if len(a.SharedSecret) != SecretSize {
		t.Fatalf("secret is %d bytes", len(a.SharedSecret))
	}
}

func TestOtherRecipientDerivesOtherSecret(t *testing.T) {
	c := loadCases(t)[1] // fixed-pair-1
	other, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decapsulate(other, c.KeyShare)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Expect.OK || hex.EncodeToString(got) == c.Expect.SharedSecret {
		t.Fatalf("%s: another recipient key derived the same secret", c.Name)
	}
}

func TestDecapsulateRejectsKey(t *testing.T) {
	x, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for name, k := range map[string]*ecdh.PrivateKey{"nil": nil, "x25519": x} {
		if _, err := Decapsulate(k, "did:key:zDnaExample"); !errors.Is(err, ErrNotP256) {
			t.Errorf("%s: got %v, want ErrNotP256", name, err)
		}
	}
}

// TestWriteVerifyValues writes Go-produced key shares for
// scripts/space-vectors.mjs --verify when ATMAIL_SPACES_VERIFY_OUT names a
// file:
//
//	ATMAIL_SPACES_VERIFY_OUT=/tmp/kem.json go test ./atmail/internal/spaces/kem -run WriteVerify
//	node scripts/space-vectors.mjs /path/to/atproto --verify /tmp/kem.json
func TestWriteVerifyValues(t *testing.T) {
	out := os.Getenv("ATMAIL_SPACES_VERIFY_OUT")
	if out == "" {
		t.Skip("ATMAIL_SPACES_VERIFY_OUT is not set")
	}
	type value struct {
		Name                string `json:"name"`
		RecipientPrivateKey string `json:"recipientPrivateKey"`
		KeyShare            string `json:"keyShare"`
		SharedSecret        string `json:"sharedSecret"`
	}
	var values []value
	for _, c := range loadCases(t) {
		if !c.Expect.OK {
			continue
		}
		e, err := Encapsulate(c.RecipientKey)
		if err != nil {
			t.Fatal(err)
		}
		values = append(values, value{
			Name:                "go-" + c.Name,
			RecipientPrivateKey: c.RecipientPrivateKey,
			KeyShare:            e.KeyShare,
			SharedSecret:        hex.EncodeToString(e.SharedSecret),
		})
	}
	b, err := json.MarshalIndent(map[string]any{"kem": values}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d values to %s", len(values), out)
}

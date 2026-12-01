package httpsig

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atcrypto"

	"github.com/shindakun/atmail.network/atmail/internal/spaces/sig"
	"github.com/shindakun/atmail.network/internal/conformance"
)

type vectorFile struct {
	CredentialPrivateKey string `json:"credentialPrivateKey"`
	CredentialKey        string `json:"credentialKey"`
	Authorization        string `json:"authorization"`
	Audience             string `json:"audience"`
	SignatureInput       string `json:"signatureInput"`
	SignatureBase        string `json:"signatureBase"`
	Cases                []struct {
		Name    string            `json:"name"`
		KeyID   string            `json:"keyId"`
		Headers map[string]string `json:"headers"`
		Expect  struct {
			OK      bool   `json:"ok"`
			Error   string `json:"error"`
			Message string `json:"message"`
		} `json:"expect"`
	} `json:"cases"`
}

func load(t *testing.T) vectorFile {
	t.Helper()
	b, err := conformance.Read("spaces/httpsig.json")
	if err != nil {
		t.Fatal(err)
	}
	var f vectorFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) == 0 {
		t.Fatal("no httpsig vectors")
	}
	return f
}

func key(t *testing.T, f vectorFile) *atcrypto.PrivateKeyP256 {
	t.Helper()
	b, err := hex.DecodeString(f.CredentialPrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	k, err := atcrypto.ParsePrivateBytesP256(b)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func toHeader(m map[string]string) http.Header {
	h := http.Header{}
	for k, v := range m {
		h.Set(k, v)
	}
	return h
}

func TestSigningStrings(t *testing.T) {
	f := load(t)
	params, err := SignatureInput()
	if err != nil || params != f.SignatureInput {
		t.Fatalf("SignatureInput = %q, %v; want %q", params, err, f.SignatureInput)
	}
	base, err := sig.Base(components(), []string{f.Authorization, f.Audience}, params)
	if err != nil || string(base) != f.SignatureBase {
		t.Fatalf("base = %q, %v\nwant %q", base, err, f.SignatureBase)
	}
	if got := Audience("did:example:bob"); got != f.Audience {
		t.Fatalf("Audience = %q, want %q", got, f.Audience)
	}
}

func TestHeaders(t *testing.T) {
	f := load(t)
	credential := strings.TrimPrefix(f.Authorization, Scheme+" ")
	h, err := Headers(credential, f.Audience, key(t, f))
	if err != nil {
		t.Fatal(err)
	}
	valid := f.Cases[0]
	if valid.Name != "valid" {
		t.Fatalf("first case is %s", valid.Name)
	}
	// ECDSA in Go is randomized, so the signature differs; the rest is exact.
	for _, k := range []string{"authorization", AudienceHeader, "signature-input"} {
		if h.Get(k) != valid.Headers[k] {
			t.Errorf("%s = %q, upstream %q", k, h.Get(k), valid.Headers[k])
		}
	}
	if err := Verify(h, f.CredentialKey); err != nil {
		t.Fatalf("own headers do not verify: %v", err)
	}
	// The signature is low-S: the strict check passes too.
	pubKey, _ := key(t, f).PublicKey()
	pub := pubKey.(*atcrypto.PublicKeyP256)
	params, _ := SignatureInput()
	base, _ := sig.Base(components(), []string{h.Get("authorization"), h.Get(AudienceHeader)}, params)
	for i := 0; i < 32; i++ {
		h, _ := Headers(credential, f.Audience, key(t, f))
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(h.Get("signature"), "sig=:"), ":"))
		if err != nil || pub.HashAndVerify(base, raw) != nil {
			t.Fatalf("signature %d is not a low-S compact signature: %v", i, err)
		}
	}
}

func TestVerifyVectors(t *testing.T) {
	for _, c := range load(t).Cases {
		t.Run(c.Name, func(t *testing.T) {
			err := Verify(toHeader(c.Headers), c.KeyID)
			switch {
			case c.Expect.OK && err != nil:
				t.Fatalf("upstream accepts: %v", err)
			case !c.Expect.OK && err == nil:
				t.Fatalf("accepted; upstream: %s", c.Expect.Message)
			case !c.Expect.OK && c.Expect.Error == "SpaceSignatureError" && !errors.Is(err, ErrSignature):
				t.Fatalf("got %v; upstream signature error: %s", err, c.Expect.Message)
			}
		})
	}
}

// Node keeps the first authorization line and joins other repeated fields.
func TestRepeatedFields(t *testing.T) {
	f := load(t)
	credential := strings.TrimPrefix(f.Authorization, Scheme+" ")
	h, err := Headers(credential, f.Audience, key(t, f))
	if err != nil {
		t.Fatal(err)
	}
	extra := h.Clone()
	extra.Add("authorization", "Atproto-Space-Credential other")
	if err := Verify(extra, f.CredentialKey); err != nil {
		t.Fatalf("second authorization line: %v", err)
	}
	extra = h.Clone()
	extra.Add(AudienceHeader, "did:example:carol#atproto_pds")
	if err := Verify(extra, f.CredentialKey); !errors.Is(err, ErrSignature) {
		t.Fatalf("second audience line: %v", err)
	}
}

// TestWriteVerifyValues writes Go-signed headers for
// scripts/space-vectors.mjs --verify when ATMAIL_SPACES_VERIFY_OUT names a
// file. See docs/0003-m1-plan.md §6.2.
func TestWriteVerifyValues(t *testing.T) {
	out := os.Getenv("ATMAIL_SPACES_VERIFY_OUT")
	if out == "" {
		t.Skip("ATMAIL_SPACES_VERIFY_OUT is not set")
	}
	f := load(t)
	type value struct {
		Name    string            `json:"name"`
		KeyID   string            `json:"keyId"`
		Headers map[string]string `json:"headers"`
	}
	var values []value
	for i, credential := range []string{strings.TrimPrefix(f.Authorization, Scheme+" "), "opaque-credential"} {
		h, err := Headers(credential, f.Audience, key(t, f))
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for k := range h {
			m[strings.ToLower(k)] = h.Get(k)
		}
		values = append(values, value{Name: []string{"go-credential", "go-opaque"}[i], KeyID: f.CredentialKey, Headers: m})
	}
	b, err := json.MarshalIndent(map[string]any{"httpsig": values}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

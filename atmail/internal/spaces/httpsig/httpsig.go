// Package httpsig signs requests that carry a space credential, as
// @atproto/space http-signature.ts defines it.
//
// The reader signs the authorization and atproto-space-audience headers with
// the P-256 key its credential is bound to (cnf.kid), as an RFC 9421 signature
// tagged atproto-space-credential:
//
//	authorization: Atproto-Space-Credential <jwt>
//	atproto-space-audience: <repo DID>
//	signature-input: sig=("authorization" "atproto-space-audience");tag="atproto-space-credential"
//	signature: sig=:<64-byte compact signature, padded base64>:
//
// The audience is the bare DID of the repo the request reads, or of the space
// authority for listWriters. The PDS rejects anything that is not a DID and
// compares it with the request.
package httpsig

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/atcrypto"

	"github.com/shindakun/atmail.network/atmail/internal/sf"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/sig"
)

// Signature constants.
const (
	Scheme = "Atproto-Space-Credential"
	Label  = "sig"
	Alg    = "ecdsa-p256-sha256"
	Tag    = "atproto-space-credential"

	AudienceHeader = "atproto-space-audience"
)

// ErrSignature wraps every verification failure.
var ErrSignature = errors.New("httpsig")

func fail(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrSignature, fmt.Sprintf(format, args...))
}

// components are the covered components, in order.
func components() []sf.Item {
	return []sf.Item{{Value: sf.String("authorization")}, {Value: sf.String(AudienceHeader)}}
}

// SignatureInput returns the signature parameters, without the label.
func SignatureInput() (string, error) {
	return sf.InnerList{
		Items:  components(),
		Params: sf.Params{{Key: "tag", Value: sf.String(Tag)}},
	}.Serialize()
}

// Headers returns the four headers of a request authorized by credential, a
// space credential JWT, for audience. key is the credential's bound key.
func Headers(credential, audience string, key *atcrypto.PrivateKeyP256) (http.Header, error) {
	authorization := Scheme + " " + credential
	params, err := SignatureInput()
	if err != nil {
		return nil, err
	}
	base, err := sig.Base(components(), []string{authorization, audience}, params)
	if err != nil {
		return nil, err
	}
	signature, err := key.HashAndSign(base) // Low-S, 64 bytes.
	if err != nil {
		return nil, err
	}
	value, err := sf.Item{Value: sf.Bytes(signature)}.Serialize()
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set("authorization", authorization)
	h.Set(AudienceHeader, audience)
	h.Set("signature-input", Label+"="+params)
	h.Set("signature", Label+"="+value)
	return h, nil
}

// Verify checks the signature on a request against keyID, the P-256 did:key
// the credential is bound to. It is the repo host's side; tests and fake hosts
// use it. Headers are read as Node presents them to upstream: the first
// authorization line, and other repeated fields joined with ", ". As upstream
// does, it accepts a high-S signature.
func Verify(h http.Header, keyID string) error {
	authorization := h.Get("authorization")
	if authorization == "" {
		return fail(`missing or malformed "authorization" field`)
	}
	audience, _ := sig.Field(h, AudienceHeader)
	if audience == "" {
		return fail(`missing or malformed %q field`, AudienceHeader)
	}
	found, err := sig.Find(h, sig.Requirements{
		Tag:        Tag,
		Components: components(),
		Alg:        Alg,
		KeyID:      keyID,
	})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrSignature, err)
	}
	parsed, err := atcrypto.ParsePublicDIDKey(keyID)
	if err != nil {
		return fail("signature key must be a P-256 did:key")
	}
	pub, ok := parsed.(*atcrypto.PublicKeyP256)
	if !ok {
		return fail("signature key must be a P-256 did:key")
	}
	base, err := sig.Base(components(), []string{authorization, audience}, found.Params)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrSignature, err)
	}
	if len(found.Signature) != 64 || pub.HashAndVerifyLenient(base, found.Signature) != nil {
		return fail("invalid HTTP message signature")
	}
	return nil
}

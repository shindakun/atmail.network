// Package token parses space credentials, as @atproto/space credential.ts
// parseSpaceToken does for the credential type.
//
// A reader parses its credentials only. It never checks their signatures: the
// repo host does that (design decision D11).
package token

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// Credential token constants.
const (
	CredentialTyp = "atproto-space-credential+jwt"
	Kid           = "#atproto"
	// MaxAge is the longest lifetime a credential may claim.
	MaxAge = 3600 * time.Second
	// ReuseMargin is how long a credential must have left to be reused.
	ReuseMargin = 10 * time.Second
)

// ErrToken wraps every parse failure.
var ErrToken = errors.New("token")

func fail(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrToken, fmt.Sprintf(format, args...))
}

// Credential is a parsed space credential.
type Credential struct {
	// Raw is the token as received.
	Raw string
	// Header and Payload are the decoded JSON parts.
	Header  map[string]any
	Payload map[string]any
	// Iss and Sub are the issuer and subject when they are strings.
	Iss, Sub string
	// IssuedAt and ExpiresAt are iat and exp.
	IssuedAt, ExpiresAt time.Time
	// JTI is the token ID.
	JTI string
	// KeyID is cnf.kid: the DID of the key the credential is bound to.
	KeyID string
	// SigningInput and Signature are the signed bytes and the signature, for
	// a verifier. A reader does not check them.
	SigningInput []byte
	Signature    []byte
}

// ParseCredential checks the structure of a space credential. The checks run
// in upstream's order: three parts, typ, alg, kid, iss, sub, exp, cnf.kid,
// jti, the lifetime, then the signature part, which must decode.
func ParseCredential(jwt string) (*Credential, error) {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return nil, fail("malformed token: expected 3 parts")
	}
	header, err := decodePart(parts[0], "header")
	if err != nil {
		return nil, err
	}
	payload, err := decodePart(parts[1], "payload")
	if err != nil {
		return nil, err
	}

	if typ, _ := header["typ"].(string); typ != CredentialTyp {
		return nil, fail("wrong token type: expected %q, got %q", CredentialTyp, jsString(header["typ"]))
	}
	if alg, _ := header["alg"].(string); alg == "" {
		return nil, fail(`missing token "alg"`)
	}
	if kid, _ := header["kid"].(string); kid != Kid {
		return nil, fail(`wrong token "kid": expected %q, got %q`, Kid, jsString(header["kid"]))
	}
	if !truthy(payload["iss"]) {
		return nil, fail(`missing token "iss"`)
	}
	if !truthy(payload["sub"]) {
		return nil, fail(`missing token "sub"`)
	}
	exp, ok := payload["exp"].(float64)
	if !ok {
		return nil, fail(`missing token "exp"`)
	}
	cnf, _ := payload["cnf"].(map[string]any)
	kid, _ := cnf["kid"].(string)
	if _, err := syntax.ParseDID(kid); err != nil {
		return nil, fail(`missing token "cnf.kid"`)
	}
	jti, _ := payload["jti"].(string)
	if jti == "" {
		return nil, fail(`a credential token requires a "jti"`)
	}
	iat, ok := payload["iat"].(float64)
	if !ok || exp <= iat || exp-iat > MaxAge.Seconds() {
		return nil, fail("invalid space credential lifetime")
	}

	signature, err := decodeBase64URL(parts[2])
	if err != nil {
		return nil, fail("malformed token signature: %v", err)
	}

	iss, _ := payload["iss"].(string)
	sub, _ := payload["sub"].(string)
	return &Credential{
		Raw:       jwt,
		Header:    header,
		Payload:   payload,
		Iss:       iss,
		Sub:       sub,
		IssuedAt:  unix(iat),
		ExpiresAt: unix(exp),
		JTI:       jti,
		KeyID:     kid,

		SigningInput: []byte(parts[0] + "." + parts[1]),
		Signature:    signature,
	}, nil
}

// Reusable reports whether the credential has more than ReuseMargin left at
// now.
func (c *Credential) Reusable(now time.Time) bool {
	return c.ExpiresAt.Sub(now) > ReuseMargin
}

// decodePart decodes a JWT part as upstream does: base64url with optional
// padding, UTF-8 with a leading BOM dropped, then JSON. The result must be an
// object: upstream reads fields from it and fails on anything else.
func decodePart(b64, part string) (map[string]any, error) {
	b, err := decodeBase64URL(b64)
	if err != nil {
		return nil, fail("could not parse token %s: %v", part, err)
	}
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fail("could not parse token %s: %v", part, err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fail("token %s is not a JSON object", part)
	}
	return m, nil
}

// decodeBase64URL decodes as Uint8Array.fromBase64 with the base64url
// alphabet and loose last-chunk handling: padding optional but correct when
// present.
func decodeBase64URL(s string) ([]byte, error) {
	if strings.Contains(s, "=") {
		return base64.URLEncoding.DecodeString(s)
	}
	return base64.RawURLEncoding.DecodeString(s)
}

// truthy reports JavaScript truthiness for a JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case string:
		return x != ""
	}
	return true
}

// jsString renders a value as upstream's error messages do.
func jsString(v any) string {
	if v == nil {
		return "undefined"
	}
	return fmt.Sprint(v)
}

func unix(sec float64) time.Time {
	whole, frac := math.Modf(sec)
	return time.Unix(int64(whole), int64(frac*1e9)).UTC()
}

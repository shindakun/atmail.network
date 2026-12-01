// Package sig holds the RFC 9421 HTTP message signature pieces that Spaces
// credential signatures and MACs share, as @atproto/space http-signature.ts
// defines them.
//
// Header access follows the Fetch Headers that upstream reads: a repeated
// field is its lines joined with ", ", and a value is a byte string.
package sig

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/shindakun/atmail.network/atmail/internal/sf"
)

// Field returns the value of the header name as Fetch Headers.get does: every
// line of a repeated field, joined with ", ". ok is false when it is absent.
func Field(h http.Header, name string) (value string, ok bool) {
	v := h.Values(name)
	if len(v) == 0 {
		return "", false
	}
	return strings.Join(v, ", "), true
}

// Requirements are what a verifier requires of the signature it checks.
type Requirements struct {
	// Tag identifies the signature among any others.
	Tag string
	// Components are exactly the components it must cover, in order.
	Components []sf.Item
	// Alg and KeyID must match the alg and keyid parameters when present.
	Alg   string
	KeyID string
}

// Found is the signature that met the requirements.
type Found struct {
	// Params is the serialized inner list of the signature-input member,
	// with its parameters: the "@signature-params" value.
	Params string
	// Signature is the decoded signature or MAC.
	Signature []byte
}

// Find returns the one signature tagged req.Tag in the signature-input and
// signature headers and checks it against req. Labels carry no meaning (RFC
// 9421 §7.2.5); the tag identifies the signature. Parameters other than alg
// and keyid, such as created, are covered but not interpreted.
func Find(h http.Header, req Requirements) (Found, error) {
	inputField, ok1 := Field(h, "signature-input")
	sigField, ok2 := Field(h, "signature")
	if !ok1 || !ok2 {
		return Found{}, errors.New("missing or malformed signature headers")
	}
	inputs, err := sf.ParseDictionary(inputField)
	if err != nil {
		return Found{}, fmt.Errorf("missing or malformed signature headers: %w", err)
	}
	sigs, err := sf.ParseDictionary(sigField)
	if err != nil {
		return Found{}, fmt.Errorf("missing or malformed signature headers: %w", err)
	}

	tagged := WithTag(inputs, req.Tag)
	if len(tagged) > 1 {
		return Found{}, fmt.Errorf("more than one signature with tag %q", req.Tag)
	}
	var sig []byte
	if len(tagged) == 1 {
		if sig, err = signature(sigs, tagged[0].Key); err != nil {
			return Found{}, err
		}
	}
	if sig == nil {
		return Found{}, fmt.Errorf("missing or malformed signature with tag %q", req.Tag)
	}

	params := tagged[0].Inner
	got, err := Components(params.Items)
	if err != nil {
		return Found{}, err
	}
	want, err := Components(req.Components)
	if err != nil {
		return Found{}, err
	}
	if got != want {
		return Found{}, fmt.Errorf("signature must cover exactly %s, in order", want)
	}
	if v, ok := params.Params.Get("alg"); ok {
		if s, isStr := v.AsString(); !isStr || s != req.Alg {
			return Found{}, fmt.Errorf("signature algorithm must be %s", req.Alg)
		}
	}
	if v, ok := params.Params.Get("keyid"); ok {
		if s, isStr := v.AsString(); !isStr || s != req.KeyID {
			return Found{}, errors.New("signature keyid does not match the expected key")
		}
	}
	serialized, err := params.Serialize()
	if err != nil {
		return Found{}, err
	}
	return Found{Params: serialized, Signature: sig}, nil
}

// WithTag returns the inner-list members of a signature-input or
// accept-signature dictionary whose tag parameter is the string tag.
func WithTag(d sf.Dictionary, tag string) []sf.DictMember {
	var out []sf.DictMember
	for _, m := range d {
		if m.Inner == nil {
			continue
		}
		if v, ok := m.Inner.Params.Get("tag"); ok {
			if s, isStr := v.AsString(); isStr && s == tag {
				out = append(out, m)
			}
		}
	}
	return out
}

// signature returns the decoded byte sequence under label in a signature
// dictionary. It returns nil when the member is absent or not a bare byte
// sequence, and an error when its base64 does not decode.
func signature(sigs sf.Dictionary, label string) ([]byte, error) {
	m, ok := sigs.Get(label)
	if !ok || m.IsInnerList() || len(m.Item.Params) != 0 {
		return nil, nil
	}
	text, ok := m.Item.Value.AsBase64()
	if !ok {
		return nil, nil
	}
	b, err := DecodeBase64(text)
	if err != nil {
		return nil, err
	}
	if b == nil {
		b = []byte{}
	}
	return b, nil
}

// Components returns a covered component list without its parameters, e.g.
// ("authorization" "atproto-space-audience").
func Components(items []sf.Item) (string, error) {
	return sf.InnerList{Items: items}.Serialize()
}

// Base returns the signature base (RFC 9421 §2.5) for components with the
// given values, in order, under the serialized signature parameters.
func Base(components []sf.Item, values []string, params string) ([]byte, error) {
	if len(components) != len(values) {
		return nil, fmt.Errorf("%d components, %d values", len(components), len(values))
	}
	lines := make([]string, 0, len(components)+1)
	for i, c := range components {
		name, err := c.Serialize()
		if err != nil {
			return nil, err
		}
		lines = append(lines, name+": "+trim(values[i]))
	}
	lines = append(lines, `"@signature-params": `+params)
	return []byte(strings.Join(lines, "\n")), nil
}

// trim removes leading and trailing whitespace as JavaScript trim does on a
// Fetch byte string, where each byte is one character: tab, LF, VT, FF, CR,
// space, and 0xA0.
func trim(s string) string {
	isSpace := func(c byte) bool {
		return c == ' ' || (c >= '\t' && c <= '\r') || c == 0xa0
	}
	i, j := 0, len(s)
	for i < j && isSpace(s[i]) {
		i++
	}
	for j > i && isSpace(s[j-1]) {
		j--
	}
	return s[i:j]
}

// DecodeBase64 decodes a byte sequence's base64 text as @atproto/lex-data
// fromBase64 does on Node: Uint8Array.fromBase64 with the standard alphabet
// and loose last-chunk handling. Padding is optional but must be correct when
// present, a final chunk of one character is an error, and unused bits in the
// last character are ignored.
func DecodeBase64(text string) ([]byte, error) {
	if strings.Contains(text, "=") {
		return base64.StdEncoding.DecodeString(text)
	}
	return base64.RawStdEncoding.DecodeString(text)
}

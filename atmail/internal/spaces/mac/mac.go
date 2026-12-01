// Package mac requests and verifies the MACs that authenticate Spaces commits
// and records, as @atproto/space mac.ts defines them.
//
// A reader asks for a MAC with an accept-signature header naming a profile
// and its key share. The host answers with a header that describes the commit
// or record, plus an RFC 9421 signature over that header: HMAC-SHA256 keyed
// with the shared secret from package kem. The MAC covers the header as
// re-serialized from its parsed form.
package mac

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/internal/sf"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/repo"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/sig"
)

// Profile names a MAC profile. It is the tag of the request and the name of
// the header the MAC covers.
type Profile string

// The profiles.
const (
	CommitProfile Profile = "atproto-space-commit"
	RecordProfile Profile = "atproto-space-record"
)

// Alg is the only MAC algorithm.
const Alg = "hmac-sha256"

// label is the label this reader requests its MAC under. A host answers under
// the requested label, but the reader finds the MAC by its tag.
const label = "mac"

// ErrMAC wraps every verification failure.
var ErrMAC = errors.New("mac")

func fail(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrMAC, fmt.Sprintf(format, args...))
}

// components returns the one covered component: the profile's header, flagged
// sf as a structured field.
func components(p Profile) []sf.Item {
	return []sf.Item{{
		Value:  sf.String(string(p)),
		Params: sf.Params{{Key: "sf", Value: sf.Bool(true)}},
	}}
}

// Request returns the accept-signature header asking for a MAC under profile,
// keyed by the shared secret for keyShare. For example:
//
//	mac=("atproto-space-commit";sf);keyid="did:key:zDna...";tag="atproto-space-commit"
func Request(p Profile, keyShare string) (string, error) {
	return sf.Dictionary{{Key: label, Member: sf.Member{Inner: &sf.InnerList{
		Items: components(p),
		Params: sf.Params{
			{Key: "keyid", Value: sf.String(keyShare)},
			{Key: "tag", Value: sf.String(string(p))},
		},
	}}}}.Serialize()
}

// Params are what a reader checks a response's MAC with.
type Params struct {
	// KeyShare and SharedSecret are the encapsulation the MAC was requested
	// with.
	KeyShare     string
	SharedSecret []byte
	// Header holds the response headers.
	Header http.Header
}

// VerifyCommit checks the response MAC and that the atproto-space-commit
// header it covers describes c.
func VerifyCommit(c repo.Commit, p Params) error {
	fields, err := verify(CommitProfile, p)
	if err != nil {
		return err
	}
	// The order follows upstream: the data decodes only once the other fields
	// match.
	ver, isNum := bare(fields, "ver").AsFloat()
	data, isBytes := bare(fields, "data").AsBase64()
	if !isNum || ver != float64(c.Ver) ||
		!isString(bare(fields, "repo"), c.Repo.String()) ||
		!isString(bare(fields, "space"), c.Space.String()) ||
		!isString(bare(fields, "rev"), c.Rev.String()) ||
		!isBytes {
		return fail("commit does not match its MAC")
	}
	decoded, err := sig.DecodeBase64(data)
	if err != nil {
		return fail("commit data: %v", err)
	}
	if !bytes.Equal(decoded, c.Data) {
		return fail("commit does not match its MAC")
	}
	return nil
}

// VerifyRecord checks the response MAC and that the atproto-space-record
// header it covers names uri and cid. cid must be in its canonical form.
func VerifyRecord(uri string, cid syntax.CID, p Params) error {
	fields, err := verify(RecordProfile, p)
	if err != nil {
		return err
	}
	if !isString(bare(fields, "uri"), uri) || !isString(bare(fields, "cid"), cid.String()) {
		return fail("record does not match its MAC")
	}
	return nil
}

// verify checks the MAC requested under profile and returns the fields of the
// header it covers.
func verify(profile Profile, p Params) (sf.Dictionary, error) {
	comps := components(profile)
	found, err := sig.Find(p.Header, sig.Requirements{
		Tag:        string(profile),
		Components: comps,
		Alg:        Alg,
		KeyID:      p.KeyShare,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMAC, err)
	}
	header := string(profile)
	value, ok := sig.Field(p.Header, header)
	if !ok {
		return nil, fail("missing or malformed %s header", header)
	}
	fields, err := sf.ParseDictionary(value)
	if err != nil {
		return nil, fail("malformed %s header: %v", header, err)
	}
	covered, err := fields.Serialize()
	if err != nil {
		return nil, fail("malformed %s header: %v", header, err)
	}
	base, err := sig.Base(comps, []string{covered}, found.Params)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMAC, err)
	}
	m := hmac.New(sha256.New, p.SharedSecret)
	m.Write(base)
	if !hmac.Equal(m.Sum(nil), found.Signature) {
		return nil, fail("MAC does not match")
	}
	return fields, nil
}

// bare returns a dictionary member's bare item, ignoring its parameters. An
// absent member or an inner list gives the zero BareItem, which matches
// nothing.
func bare(d sf.Dictionary, key string) sf.BareItem {
	m, ok := d.Get(key)
	if !ok || m.IsInnerList() {
		return sf.BareItem{}
	}
	return m.Item.Value
}

func isString(b sf.BareItem, want string) bool {
	s, ok := b.AsString()
	return ok && s == want
}

// ---- Host side ----

// The host side serves tests and fake hosts. It follows @atproto/space so that
// its output matches a real repo host byte for byte.

// HostRequest is a MAC request as the host reads it from accept-signature.
type HostRequest struct {
	Label    string
	KeyShare string
	// Params is the requested inner list, serialized. The MAC uses it as
	// given.
	Params string
}

var requestParams = map[string]bool{"keyid": true, "tag": true, "alg": true}

// ParseRequest finds the MAC requested under profile in an accept-signature
// value. ok is false when no request carries the profile's tag.
func ParseRequest(value string, p Profile) (req HostRequest, ok bool, err error) {
	d, err := sf.ParseDictionary(value)
	if err != nil {
		return HostRequest{}, false, fmt.Errorf("malformed accept-signature header: %w", err)
	}
	tagged := sig.WithTag(d, string(p))
	if len(tagged) == 0 {
		return HostRequest{}, false, nil
	}
	if len(tagged) > 1 {
		return HostRequest{}, false, fmt.Errorf("more than one MAC requested with tag %q", p)
	}
	m := tagged[0]
	got, err := sig.Components(m.Inner.Items)
	if err != nil {
		return HostRequest{}, false, err
	}
	want, err := sig.Components(components(p))
	if err != nil {
		return HostRequest{}, false, err
	}
	if got != want {
		return HostRequest{}, false, fmt.Errorf("MAC must cover exactly %s", want)
	}
	for _, x := range m.Inner.Params {
		if !requestParams[x.Key] {
			return HostRequest{}, false, fmt.Errorf("unsupported MAC parameter: %s", x.Key)
		}
	}
	if v, has := m.Inner.Params.Get("alg"); has {
		if s, isStr := v.AsString(); !isStr || s != Alg {
			return HostRequest{}, false, fmt.Errorf("MAC algorithm must be %s", Alg)
		}
	}
	keyShare, _ := bareParam(m.Inner.Params, "keyid").AsString()
	if _, err := syntax.ParseDID(keyShare); err != nil {
		return HostRequest{}, false, errors.New("missing or malformed keyid")
	}
	params, err := m.Inner.Serialize()
	if err != nil {
		return HostRequest{}, false, err
	}
	return HostRequest{Label: m.Key, KeyShare: keyShare, Params: params}, true, nil
}

func bareParam(p sf.Params, key string) sf.BareItem {
	v, _ := p.Get(key)
	return v
}

// CommitHeader returns the atproto-space-commit value describing c, e.g.
// ver=1, repo="did:example:alice", space="at:space/...", rev="3mwcj3b6uak2f", data=:q3J0...=:
func CommitHeader(c repo.Commit) (string, error) {
	item := func(b sf.BareItem) sf.Member { return sf.Member{Item: sf.Item{Value: b}} }
	return sf.Dictionary{
		{Key: "ver", Member: item(sf.Integer(c.Ver))},
		{Key: "repo", Member: item(sf.String(c.Repo.String()))},
		{Key: "space", Member: item(sf.String(c.Space.String()))},
		{Key: "rev", Member: item(sf.String(c.Rev.String()))},
		{Key: "data", Member: item(sf.Bytes(c.Data))},
	}.Serialize()
}

// RecordHeader returns the atproto-space-record value naming a record, e.g.
// uri="at:space/...", cid="bafyrei...".
func RecordHeader(uri string, cid syntax.CID) (string, error) {
	return sf.Dictionary{
		{Key: "uri", Member: sf.Member{Item: sf.Item{Value: sf.String(uri)}}},
		{Key: "cid", Member: sf.Member{Item: sf.Item{Value: sf.String(cid.String())}}},
	}.Serialize()
}

// Sign returns the response headers for a covered header value under req: the
// covered header, signature-input, and signature.
func Sign(p Profile, covered string, req HostRequest, sharedSecret []byte) (http.Header, error) {
	base, err := sig.Base(components(p), []string{covered}, req.Params)
	if err != nil {
		return nil, err
	}
	m := hmac.New(sha256.New, sharedSecret)
	m.Write(base)
	mac, err := sf.Item{Value: sf.Bytes(m.Sum(nil))}.Serialize()
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set(string(p), covered)
	h.Set("signature-input", req.Label+"="+req.Params)
	h.Set("signature", req.Label+"="+mac)
	return h, nil
}

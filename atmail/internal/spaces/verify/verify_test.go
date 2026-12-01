package verify

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/mac"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/repo"
	"github.com/shindakun/atmail.network/internal/conformance"
)

type expect struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
	Message string `json:"message"`
}

type macFile struct {
	Commit []struct {
		Name   string `json:"name"`
		Commit struct {
			Ver   int64  `json:"ver"`
			Repo  string `json:"repo"`
			Space string `json:"space"`
			Rev   string `json:"rev"`
			Data  string `json:"data"`
		} `json:"commit"`
		Request struct {
			Space string `json:"space"`
			Repo  string `json:"repo"`
		} `json:"request"`
		KeyShare     string                     `json:"keyShare"`
		SharedSecret string                     `json:"sharedSecret"`
		Headers      map[string]json.RawMessage `json:"headers"`
		Expect       expect                     `json:"expect"`
	} `json:"commit"`
	Record []struct {
		Name       string `json:"name"`
		RequestURI string `json:"requestUri"`
		Record     struct {
			URI   string          `json:"uri"`
			CID   string          `json:"cid"`
			Value json.RawMessage `json:"value"`
		} `json:"record"`
		KeyShare     string                     `json:"keyShare"`
		SharedSecret string                     `json:"sharedSecret"`
		Headers      map[string]json.RawMessage `json:"headers"`
		Expect       expect                     `json:"expect"`
	} `json:"record"`
}

func load(t *testing.T) macFile {
	t.Helper()
	b, err := conformance.Read("spaces/mac.json")
	if err != nil {
		t.Fatal(err)
	}
	var f macFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Commit) == 0 || len(f.Record) == 0 {
		t.Fatal("mac.json has no cases")
	}
	return f
}

// header builds response headers from {name: value | [value, ...]}, each
// array element a separate line, as the generator sent them to Fetch Headers.
func header(t *testing.T, in map[string]json.RawMessage) http.Header {
	t.Helper()
	h := http.Header{}
	for k, raw := range in {
		var one string
		if err := json.Unmarshal(raw, &one); err == nil {
			h.Add(k, one)
			continue
		}
		var many []string
		if err := json.Unmarshal(raw, &many); err != nil {
			t.Fatalf("header %s: %s", k, raw)
		}
		for _, v := range many {
			h.Add(k, v)
		}
	}
	return h
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// check compares err with the upstream outcome. SpaceMacError maps to
// mac.ErrMAC and SpaceRepoVerificationError to ErrRepo. Upstream throws a
// plain error when base64 does not decode; any error matches it.
func check(t *testing.T, err error, want expect) {
	t.Helper()
	if want.OK {
		if err != nil {
			t.Fatalf("upstream accepts: %v", err)
		}
		return
	}
	if err == nil {
		t.Fatalf("accepted; upstream %s: %s", want.Error, want.Message)
	}
	switch want.Error {
	case "SpaceMacError":
		if !errors.Is(err, mac.ErrMAC) {
			t.Fatalf("got %v; upstream MAC error: %s", err, want.Message)
		}
	case "SpaceRepoVerificationError":
		if !errors.Is(err, ErrRepo) {
			t.Fatalf("got %v; upstream repo error: %s", err, want.Message)
		}
	}
}

func TestCommitVectors(t *testing.T) {
	for _, c := range load(t).Commit {
		t.Run(c.Name, func(t *testing.T) {
			commit := repo.Commit{
				Ver:   c.Commit.Ver,
				Repo:  syntax.DID(c.Commit.Repo),
				Space: syntax.SpaceRef(c.Commit.Space),
				Rev:   syntax.TID(c.Commit.Rev),
				Data:  mustHex(t, c.Commit.Data),
			}
			err := Commit(commit, CommitParams{
				Space: syntax.SpaceRef(c.Request.Space),
				Repo:  syntax.DID(c.Request.Repo),
				MAC: mac.Params{
					KeyShare:     c.KeyShare,
					SharedSecret: mustHex(t, c.SharedSecret),
					Header:       header(t, c.Headers),
				},
			})
			check(t, err, c.Expect)
		})
	}
}

func TestRecordVectors(t *testing.T) {
	for _, c := range load(t).Record {
		t.Run(c.Name, func(t *testing.T) {
			value, err := encoding.FromLexJSON(c.Record.Value)
			if err != nil {
				t.Fatal(err)
			}
			err = Record(
				RecordResponse{URI: c.Record.URI, CID: c.Record.CID, Value: value},
				RecordParams{URI: c.RequestURI, MAC: mac.Params{
					KeyShare:     c.KeyShare,
					SharedSecret: mustHex(t, c.SharedSecret),
					Header:       header(t, c.Headers),
				}},
			)
			check(t, err, c.Expect)
		})
	}
}

func TestParseRecordCID(t *testing.T) {
	const b32 = "bafyreidefdycgbfy3oglcb6ism3eqhyp5llsrpzxjsuac2gsy4mtrtx244"
	if got, err := ParseRecordCID(b32); err != nil || got != b32 {
		t.Fatalf("base32: %q, %v", got, err)
	}
	rejects := map[string]string{
		"raw codec":   "bafkreifq3zlstga44k3fzyxv547qwtmcfxlccs3c5a7vv4pxa5chsbnyqm",
		"upper case":  strings.ToUpper(b32),
		"mixed case":  "bAFYREIDEFDYCGBFY3OGLCB6ISM3EQHYP5LLSRPZXJSUAC2GSY4MTRTX244",
		"cidv0":       "QmYwAPJzv5CZsnA625s3Xf2nemtYgPpHdWEz79ojWnPbdG",
		"base64":      "mAXESIGQo8CMEuNuMsQfIkzZIHw/q1yi/N0qAFo0scZGezdc",
		"garbage":     "bnope",
		"empty":       "",
		"too long":    "b" + strings.Repeat("a", 128),
		"identity mh": "bafyqaaa",
	}
	for name, s := range rejects {
		if c, err := ParseRecordCID(s); err == nil {
			t.Errorf("%s: accepted %q as %q", name, s, c)
		}
	}
}

func TestCommitChecksOrder(t *testing.T) {
	// Version, repo, and space are checked before the MAC, so these fail with
	// ErrRepo even with no MAC headers at all.
	c := repo.Commit{Ver: 1, Repo: "did:example:alice", Space: "at:space/did:example:bob/network.atmail.mailbox/incoming", Rev: "3mbcq3p7ad42b"}
	p := CommitParams{Space: c.Space, Repo: c.Repo, MAC: mac.Params{Header: http.Header{}}}
	for name, mod := range map[string]func(*repo.Commit){
		"version": func(c *repo.Commit) { c.Ver = 2 },
		"repo":    func(c *repo.Commit) { c.Repo = "did:example:carol" },
		"space":   func(c *repo.Commit) { c.Space = "at:space/did:example:bob/network.atmail.mailbox/other" },
	} {
		x := c
		mod(&x)
		if err := Commit(x, p); !errors.Is(err, ErrRepo) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := Commit(c, p); !errors.Is(err, mac.ErrMAC) {
		t.Errorf("no MAC headers: %v", err)
	}
}

package mac

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/internal/spaces/repo"
	"github.com/shindakun/atmail.network/internal/conformance"
)

const (
	keyShare   = "did:key:zDnaExample"
	space      = "at:space/did:example:space/app.bsky.group/test"
	commitReq  = `mac=("atproto-space-commit";sf);keyid="did:key:zDnaExample";tag="atproto-space-commit"`
	recordReq  = `mac=("atproto-space-record";sf);keyid="did:key:zDnaExample";tag="atproto-space-record"`
	upstreamV  = `ver=1, repo="did:example:alice", space="at:space/did:example:space/app.bsky.group/test", rev="3kbcq3p7ad400", data=:AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=:`
	upstreamID = "bafyreidefdycgbfy3oglcb6ism3eqhyp5llsrpzxjsuac2gsy4mtrtx244"
)

var (
	secret = bytes.Repeat([]byte{7}, 32)
	commit = repo.Commit{Ver: 1, Repo: "did:example:alice", Space: space, Rev: "3kbcq3p7ad400", Data: bytes.Repeat([]byte{1}, 32)}
)

func hostSign(t *testing.T, p Profile, request, covered string, key []byte) http.Header {
	t.Helper()
	req, ok, err := ParseRequest(request, p)
	if err != nil || !ok {
		t.Fatalf("ParseRequest: %v, %v", ok, err)
	}
	h, err := Sign(p, covered, req, key)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// The upstream strings (mac.test.ts:92-97, 202-203, 313-314).
func TestUpstreamStrings(t *testing.T) {
	for p, want := range map[Profile]string{CommitProfile: commitReq, RecordProfile: recordReq} {
		if got, err := Request(p, keyShare); err != nil || got != want {
			t.Errorf("Request(%s) = %q, %v; want %q", p, got, err, want)
		}
	}
	covered, err := CommitHeader(commit)
	if err != nil || covered != upstreamV {
		t.Fatalf("CommitHeader = %q, %v; want %q", covered, err, upstreamV)
	}
	uri := space + "/did:example:alice/app.bsky.feed.post/1"
	rh, err := RecordHeader(uri, upstreamID)
	if want := `uri="` + uri + `", cid="` + upstreamID + `"`; err != nil || rh != want {
		t.Fatalf("RecordHeader = %q, %v; want %q", rh, err, want)
	}

	// The host answers under the label it was asked with.
	h := hostSign(t, CommitProfile, "sig1="+commitReq[len("mac="):], covered, secret)
	params := commitReq[len("mac="):]
	base := `"atproto-space-commit";sf: ` + upstreamV + "\n\"@signature-params\": " + params
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(base))
	want := http.Header{}
	want.Set("atproto-space-commit", upstreamV)
	want.Set("signature-input", "sig1="+params)
	want.Set("signature", "sig1=:"+base64.StdEncoding.EncodeToString(m.Sum(nil))+":")
	for k := range want {
		if h.Get(k) != want.Get(k) {
			t.Errorf("%s = %q, want %q", k, h.Get(k), want.Get(k))
		}
	}
	if err := VerifyCommit(commit, Params{KeyShare: keyShare, SharedSecret: secret, Header: h}); err != nil {
		t.Fatalf("own response does not verify: %v", err)
	}
}

type vectorCommit struct {
	Name   string `json:"name"`
	Commit struct {
		Ver   int64  `json:"ver"`
		Repo  string `json:"repo"`
		Space string `json:"space"`
		Rev   string `json:"rev"`
		Data  string `json:"data"`
	} `json:"commit"`
	KeyShare     string          `json:"keyShare"`
	SharedSecret string          `json:"sharedSecret"`
	Headers      json.RawMessage `json:"headers"`
}

// Sign reproduces upstream's response headers for the same commit, request,
// and secret.
func TestSignMatchesUpstream(t *testing.T) {
	b, err := conformance.Read("spaces/mac.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Commit []vectorCommit `json:"commit"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	var v *vectorCommit
	for i := range file.Commit {
		if file.Commit[i].Name == "valid" {
			v = &file.Commit[i]
		}
	}
	if v == nil {
		t.Fatal("no valid commit case")
	}
	var headers map[string]string
	if err := json.Unmarshal(v.Headers, &headers); err != nil {
		t.Fatal(err)
	}
	data, _ := hex.DecodeString(v.Commit.Data)
	key, _ := hex.DecodeString(v.SharedSecret)
	c := repo.Commit{Ver: v.Commit.Ver, Repo: syntax.DID(v.Commit.Repo), Space: syntax.SpaceRef(v.Commit.Space), Rev: syntax.TID(v.Commit.Rev), Data: data}
	covered, err := CommitHeader(c)
	if err != nil {
		t.Fatal(err)
	}
	request, err := Request(CommitProfile, v.KeyShare)
	if err != nil {
		t.Fatal(err)
	}
	h := hostSign(t, CommitProfile, request, covered, key)
	if len(headers) != 3 {
		t.Fatalf("upstream sent %d headers", len(headers))
	}
	for k, want := range headers {
		if got := h.Get(k); got != want {
			t.Errorf("%s = %q, upstream %q", k, got, want)
		}
	}
}

func TestParseRequest(t *testing.T) {
	req, ok, err := ParseRequest(commitReq+", "+recordReq, RecordProfile)
	if err != nil || !ok || req.Label != "mac" || req.KeyShare != keyShare || req.Params != recordReq[len("mac="):] {
		t.Fatalf("got %+v, %v, %v", req, ok, err)
	}
	if _, ok, err := ParseRequest(commitReq, RecordProfile); ok || err != nil {
		t.Fatalf("found a record request in a commit request: %v, %v", ok, err)
	}
	withAlg := `mac=("atproto-space-commit";sf);keyid="did:key:zDnaExample";tag="atproto-space-commit";alg="hmac-sha256"`
	if _, ok, err := ParseRequest(withAlg, CommitProfile); !ok || err != nil {
		t.Fatalf("alg hmac-sha256 rejected: %v, %v", ok, err)
	}
	rejects := map[string]string{
		"duplicate tag":   commitReq + ", m2=" + commitReq[len("mac="):],
		"other component": `mac=("content-type");keyid="did:key:zDnaExample";tag="atproto-space-commit"`,
		"no sf flag":      `mac=("atproto-space-commit");keyid="did:key:zDnaExample";tag="atproto-space-commit"`,
		"unknown param":   commitReq + ";created=1",
		"other alg":       commitReq + `;alg="ecdsa-p256-sha256"`,
		"alg token":       commitReq + `;alg=hmac-sha256`,
		"keyid not a did": `mac=("atproto-space-commit";sf);keyid="key-1";tag="atproto-space-commit"`,
		"no keyid":        `mac=("atproto-space-commit";sf);tag="atproto-space-commit"`,
		"not sf":          `mac=(`,
	}
	for name, v := range rejects {
		if _, _, err := ParseRequest(v, CommitProfile); err == nil {
			t.Errorf("%s: accepted %q", name, v)
		}
	}
}

func TestVerifyFailures(t *testing.T) {
	covered, _ := CommitHeader(commit)
	good := hostSign(t, CommitProfile, commitReq, covered, secret)
	params := func(h http.Header) Params { return Params{KeyShare: keyShare, SharedSecret: secret, Header: h} }

	other := commit
	other.Rev = "3kbcq3p7ad401"
	if err := VerifyCommit(other, params(good)); !errors.Is(err, ErrMAC) {
		t.Errorf("other rev: %v", err)
	}
	if err := VerifyCommit(commit, Params{KeyShare: keyShare, SharedSecret: bytes.Repeat([]byte{8}, 32), Header: good}); !errors.Is(err, ErrMAC) {
		t.Errorf("other secret: %v", err)
	}
	noCovered := good.Clone()
	noCovered.Del("atproto-space-commit")
	if err := VerifyCommit(commit, params(noCovered)); !errors.Is(err, ErrMAC) {
		t.Errorf("no covered header: %v", err)
	}
	badCovered := good.Clone()
	badCovered.Set("atproto-space-commit", "ver=")
	if err := VerifyCommit(commit, params(badCovered)); !errors.Is(err, ErrMAC) {
		t.Errorf("unparseable covered header: %v", err)
	}
	// A record MAC is not a commit MAC, and the reverse.
	uri := space + "/did:example:alice/app.bsky.feed.post/1"
	rh, _ := RecordHeader(uri, upstreamID)
	rec := hostSign(t, RecordProfile, recordReq, rh, secret)
	if err := VerifyRecord(uri, upstreamID, params(rec)); err != nil {
		t.Errorf("record: %v", err)
	}
	if err := VerifyCommit(commit, params(rec)); !errors.Is(err, ErrMAC) {
		t.Errorf("record MAC as commit: %v", err)
	}
	if err := VerifyRecord(uri+"2", upstreamID, params(rec)); !errors.Is(err, ErrMAC) {
		t.Errorf("other uri: %v", err)
	}
}

// TestWriteVerifyValues writes Go-produced MAC requests for
// scripts/space-vectors.mjs --verify when ATMAIL_SPACES_VERIFY_OUT names a
// file. See docs/0003-m1-plan.md §6.2.
func TestWriteVerifyValues(t *testing.T) {
	out := os.Getenv("ATMAIL_SPACES_VERIFY_OUT")
	if out == "" {
		t.Skip("ATMAIL_SPACES_VERIFY_OUT is not set")
	}
	type value struct {
		Name     string  `json:"name"`
		Profile  Profile `json:"profile"`
		KeyShare string  `json:"keyShare"`
		Header   string  `json:"header"`
	}
	k, err := atcrypto.GeneratePrivateKeyP256()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := k.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	var values []value
	for _, p := range []Profile{CommitProfile, RecordProfile} {
		h, err := Request(p, pub.DIDKey())
		if err != nil {
			t.Fatal(err)
		}
		values = append(values, value{Name: "go-" + string(p), Profile: p, KeyShare: pub.DIDKey(), Header: h})
	}
	b, err := json.MarshalIndent(map[string]any{"macRequest": values}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

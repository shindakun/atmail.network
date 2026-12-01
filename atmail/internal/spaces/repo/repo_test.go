package repo

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"slices"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/internal/conformance"
)

type opsFile struct {
	Snapshot struct {
		Records []Record `json:"records"`
		Digest  string   `json:"digest"`
	} `json:"snapshot"`
	Ops   []opStep `json:"ops"`
	Final struct {
		State  string `json:"state"`
		Digest string `json:"digest"`
	} `json:"final"`
}

// UnmarshalJSON reads a vector record: {collection, rkey, cid}.
func (r *Record) UnmarshalJSON(b []byte) error {
	var v struct{ Collection, RKey, CID string }
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*r = Record{Collection: syntax.NSID(v.Collection), RKey: syntax.RecordKey(v.RKey), CID: syntax.CID(v.CID)}
	return nil
}

// opStep is a vector op, {collection, rkey, cid, prev} with null for an
// absent CID, and the digest after it.
type opStep struct {
	Collection string  `json:"collection"`
	RKey       string  `json:"rkey"`
	CID        *string `json:"cid"`
	Prev       *string `json:"prev"`
	Digest     string  `json:"digest"`
}

func (s opStep) op() Op {
	o := Op{Collection: syntax.NSID(s.Collection), RKey: syntax.RecordKey(s.RKey)}
	if s.CID != nil {
		o.CID = syntax.CID(*s.CID)
	}
	if s.Prev != nil {
		o.Prev = syntax.CID(*s.Prev)
	}
	return o
}

func loadOps(t *testing.T) opsFile {
	t.Helper()
	b, err := conformance.Read("spaces/ops.json")
	if err != nil {
		t.Fatal(err)
	}
	var f opsFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Snapshot.Records) == 0 || len(f.Ops) == 0 {
		t.Fatal("ops.json has no snapshot or ops")
	}
	return f
}

func hexDigest(c *Contents) string {
	d := c.Digest()
	return hex.EncodeToString(d[:])
}

func TestVectors(t *testing.T) {
	f := loadOps(t)
	c := FromRecords(f.Snapshot.Records)
	if got := hexDigest(c); got != f.Snapshot.Digest {
		t.Fatalf("snapshot digest %s, want %s", got, f.Snapshot.Digest)
	}
	ops := make([]Op, 0, len(f.Ops))
	for i, step := range f.Ops {
		op := step.op()
		if step.Digest == "" || op.Collection == "" || (op.CID == "" && op.Prev == "") {
			t.Fatalf("op %d did not decode: %+v", i, step)
		}
		c.Apply(op)
		if got := hexDigest(c); got != step.Digest {
			t.Fatalf("op %d (%+v): digest %s, want %s", i, op, got, step.Digest)
		}
		ops = append(ops, op)
	}
	if got := hexDigest(c); got != f.Final.Digest {
		t.Fatalf("final digest %s, want %s", got, f.Final.Digest)
	}
	state, err := base64.StdEncoding.DecodeString(f.Final.State)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(c.State(), state) {
		t.Fatal("final state differs")
	}

	// ApplyAll gives the same result as applying one op at a time.
	all := FromRecords(f.Snapshot.Records).ApplyAll(ops)
	if hexDigest(all) != f.Final.Digest {
		t.Fatal("ApplyAll differs from Apply")
	}

	// A persisted state resumes where it left off.
	resumed, err := FromState(state)
	if err != nil {
		t.Fatal(err)
	}
	if hexDigest(resumed) != f.Final.Digest {
		t.Fatal("FromState digest differs")
	}
}

func TestRecordOrderIndependent(t *testing.T) {
	f := loadOps(t)
	rev := slices.Clone(f.Snapshot.Records)
	slices.Reverse(rev)
	if hexDigest(FromRecords(rev)) != f.Snapshot.Digest {
		t.Fatal("digest depends on record order")
	}
}

func TestElement(t *testing.T) {
	got := Element("network.atmail.test", "3mbcq3p7ad401", "bafyreidefdycgbfy3oglcb6ism3eqhyp5llsrpzxjsuac2gsy4mtrtx244")
	if want := "network.atmail.test/3mbcq3p7ad401/bafyreidefdycgbfy3oglcb6ism3eqhyp5llsrpzxjsuac2gsy4mtrtx244"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestCommit(t *testing.T) {
	f := loadOps(t)
	c := FromRecords(f.Snapshot.Records)
	const space = syntax.SpaceRef("at:space/did:example:bob/network.atmail.mailbox/incoming")
	commit := c.Commit(space, "did:example:alice", "3mbcq3p7ad42b")
	if commit.Ver != CommitVersion || commit.Repo != "did:example:alice" || commit.Space != space || commit.Rev != "3mbcq3p7ad42b" {
		t.Fatalf("commit fields %+v", commit)
	}
	if hex.EncodeToString(commit.Data) != f.Snapshot.Digest {
		t.Fatalf("commit data %x, want %s", commit.Data, f.Snapshot.Digest)
	}
	if !c.Matches(commit) {
		t.Fatal("contents do not match their own commit")
	}
	c.Remove(f.Snapshot.Records[0])
	if c.Matches(commit) {
		t.Fatal("contents match after a record was removed")
	}
	if (&Contents{}).Matches(Commit{Data: nil}) {
		t.Fatal("empty contents match a commit with no data")
	}
}

func TestEmptyRepo(t *testing.T) {
	var zero Contents
	fromNil, err := FromState(nil)
	if err != nil {
		t.Fatal(err)
	}
	if hexDigest(&zero) != hexDigest(fromNil) || hexDigest(&zero) != hexDigest(FromRecords(nil)) {
		t.Fatal("empty repos differ")
	}
	if _, err := FromState([]byte{1, 2, 3}); err == nil {
		t.Fatal("FromState accepted a short state")
	}
}

// A delete then a re-create of the same record leaves the repo unchanged.
func TestDeleteThenCreate(t *testing.T) {
	f := loadOps(t)
	r := f.Snapshot.Records[0]
	c := FromRecords(f.Snapshot.Records)
	before := hexDigest(c)
	c.Apply(Op{Collection: r.Collection, RKey: r.RKey, Prev: r.CID})
	if hexDigest(c) == before {
		t.Fatal("delete changed nothing")
	}
	c.Apply(Op{Collection: r.Collection, RKey: r.RKey, CID: r.CID})
	if hexDigest(c) != before {
		t.Fatal("re-create did not restore the digest")
	}
}

// Package repo models the contents of a Spaces repo and its commit, as
// @atproto/space repo-commit.ts defines them.
//
// A commit names a repo in a space at a revision and carries the LtHash digest
// of the repo's records. It has no signature: the repo host authenticates it
// to each reader with a MAC.
package repo

import (
	"bytes"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/internal/spaces/lthash"
)

// CommitVersion is the only commit version.
const CommitVersion = 1

// Commit describes a repo at a revision.
type Commit struct {
	Ver   int64
	Repo  syntax.DID
	Space syntax.SpaceRef
	Rev   syntax.TID
	Data  []byte // LtHash digest of the records.
}

// Record identifies one record and its contents.
type Record struct {
	Collection syntax.NSID
	RKey       syntax.RecordKey
	CID        syntax.CID
}

// Op is one change to a repo. A create has no Prev, a delete no CID, an update
// both.
type Op struct {
	Collection syntax.NSID
	RKey       syntax.RecordKey
	CID        syntax.CID // Empty for a delete.
	Prev       syntax.CID // Empty for a create.
}

// Element returns the string a record contributes to the set hash:
// <collection>/<rkey>/<cid>.
func Element(collection syntax.NSID, rkey syntax.RecordKey, cid syntax.CID) string {
	return fmt.Sprintf("%s/%s/%s", collection, rkey, cid)
}

// Contents tracks the set hash of a repo's records. The zero value is an empty
// repo.
type Contents struct {
	hash lthash.Hash
}

// FromState returns contents with a persisted LtHash state. An empty state
// gives an empty repo.
func FromState(state []byte) (*Contents, error) {
	h, err := lthash.FromState(state)
	if err != nil {
		return nil, err
	}
	return &Contents{hash: *h}, nil
}

// FromRecords returns the contents of a repo holding records.
func FromRecords(records []Record) *Contents {
	c := &Contents{}
	for _, r := range records {
		c.Add(r)
	}
	return c
}

// Add adds a record.
func (c *Contents) Add(r Record) *Contents {
	c.hash.Add(Element(r.Collection, r.RKey, r.CID))
	return c
}

// Remove removes a record.
func (c *Contents) Remove(r Record) *Contents {
	c.hash.Remove(Element(r.Collection, r.RKey, r.CID))
	return c
}

// Apply applies op: it removes Prev if set, then adds CID if set.
func (c *Contents) Apply(op Op) *Contents {
	if op.Prev != "" {
		c.Remove(Record{Collection: op.Collection, RKey: op.RKey, CID: op.Prev})
	}
	if op.CID != "" {
		c.Add(Record{Collection: op.Collection, RKey: op.RKey, CID: op.CID})
	}
	return c
}

// ApplyAll applies ops in order.
func (c *Contents) ApplyAll(ops []Op) *Contents {
	for _, op := range ops {
		c.Apply(op)
	}
	return c
}

// State returns the LtHash state, for persistence.
func (c *Contents) State() []byte { return c.hash.State() }

// Digest returns the LtHash digest.
func (c *Contents) Digest() [32]byte { return c.hash.Digest() }

// Matches reports whether the contents match commit's digest. It says nothing
// about authenticity: verify the commit's MAC first.
func (c *Contents) Matches(commit Commit) bool {
	d := c.Digest()
	return bytes.Equal(d[:], commit.Data)
}

// Commit returns a commit over the current contents.
func (c *Contents) Commit(space syntax.SpaceRef, repo syntax.DID, rev syntax.TID) Commit {
	d := c.Digest()
	return Commit{Ver: CommitVersion, Repo: repo, Space: space, Rev: rev, Data: d[:]}
}

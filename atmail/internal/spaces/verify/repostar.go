package verify

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"

	"github.com/shindakun/atmail.network/atmail/internal/spaces/lexcbor"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/repo"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/star"
)

// RepoType is the $type of a repo archive's metadata.
const RepoType = "atproto-space-repo"

// RepoRecord is one record from a repo archive. Bytes is its encoding as
// received; CID is computed from those bytes.
type RepoRecord struct {
	Collection syntax.NSID
	RKey       syntax.RecordKey
	CID        syntax.CID
	Bytes      []byte
}

// RepoArchive streams the records of a repo archive. The records are trusted
// only once Next has returned io.EOF: that is when the set of records has
// matched the commit.
type RepoArchive struct {
	// Commit is the commit from the archive's metadata.
	Commit repo.Commit

	star     *star.Reader
	contents repo.Contents
	prevKey  []byte
	err      error
}

// ReadRepo reads a repo archive without authenticating its commit. The
// records are still checked against the commit's data. A host importing an
// account's own repo uses it; a reader uses RepoSTAR.
func ReadRepo(r io.Reader) (*RepoArchive, error) {
	sr, err := star.NewReader(r, star.RepoLimits)
	if err != nil {
		return nil, err
	}
	c, err := repoMeta(sr.Meta)
	if err != nil {
		return nil, err
	}
	if c.Ver != repo.CommitVersion {
		return nil, fail("unsupported commit version: %d", c.Ver)
	}
	return &RepoArchive{Commit: c, star: sr}, nil
}

// RepoSTAR reads a repo archive and verifies its commit against the response
// MAC before any record is read. Drain Next to io.EOF before trusting what it
// returned.
func RepoSTAR(r io.Reader, p CommitParams) (*RepoArchive, error) {
	a, err := ReadRepo(r)
	if err != nil {
		return nil, err
	}
	if err := Commit(a.Commit, p); err != nil {
		return nil, err
	}
	return a, nil
}

// RepoSTARAll verifies a repo archive and returns all its records.
func RepoSTARAll(r io.Reader, p CommitParams) (repo.Commit, []RepoRecord, error) {
	a, err := RepoSTAR(r, p)
	if err != nil {
		return repo.Commit{}, nil, err
	}
	var out []RepoRecord
	for {
		rec, err := a.Next()
		if errors.Is(err, io.EOF) {
			return a.Commit, out, nil
		}
		if err != nil {
			return repo.Commit{}, nil, err
		}
		out = append(out, rec)
	}
}

// Next returns the next record. It returns io.EOF at the end of the archive
// once the records match the commit, and an error otherwise.
func (a *RepoArchive) Next() (RepoRecord, error) {
	if a.err != nil {
		return RepoRecord{}, a.err
	}
	rec, err := a.next()
	if err != nil {
		a.err = err
	}
	return rec, err
}

func (a *RepoArchive) next() (RepoRecord, error) {
	key, value, err := a.star.Next()
	if errors.Is(err, io.EOF) {
		if !a.contents.Matches(a.Commit) {
			return RepoRecord{}, fail("records do not match the commit data")
		}
		return RepoRecord{}, io.EOF
	}
	if err != nil {
		return RepoRecord{}, err
	}
	path := string(key)
	collection, rkey, err := parseRecordPath(path)
	if err != nil {
		return RepoRecord{}, err
	}
	if a.prevKey != nil && bytes.Compare(key, a.prevKey) <= 0 {
		return RepoRecord{}, fail("records out of order at %s", path)
	}
	a.prevKey = key
	kind, err := lexcbor.Check(value)
	if err != nil {
		return RepoRecord{}, fail("invalid record cbor at %s: %v", path, err)
	}
	if kind != lexcbor.KindMap {
		return RepoRecord{}, fail("invalid record at %s", path)
	}
	c, err := cid.V1Builder{Codec: cid.DagCBOR, MhType: multihash.SHA2_256}.Sum(value)
	if err != nil {
		return RepoRecord{}, err
	}
	rec := RepoRecord{Collection: collection, RKey: rkey, CID: syntax.CID(c.String()), Bytes: value}
	a.contents.Add(repo.Record{Collection: rec.Collection, RKey: rec.RKey, CID: rec.CID})
	return rec, nil
}

// parseRecordPath splits <collection>/<rkey>.
func parseRecordPath(path string) (syntax.NSID, syntax.RecordKey, error) {
	parts := strings.Split(path, "/")
	if len(parts) != 2 {
		return "", "", fail("invalid record path: %s", path)
	}
	collection, err := syntax.ParseNSID(parts[0])
	if err != nil {
		return "", "", fail("invalid NSID in record path: %s", path)
	}
	rkey, err := syntax.ParseRecordKey(parts[1])
	if err != nil {
		return "", "", fail("invalid record key in record path: %s", path)
	}
	return collection, rkey, nil
}

// repoMeta reads the commit from repo archive metadata:
// {$type: "atproto-space-repo", ver, repo, space, rev, data}. Other fields
// are allowed.
func repoMeta(m map[string]any) (repo.Commit, error) {
	bad := func(field, why string) error {
		return fail("invalid repo metadata: %s at $.%s", why, field)
	}
	if m["$type"] != RepoType {
		return repo.Commit{}, bad("$type", fmt.Sprintf("expected %q", RepoType))
	}
	ver, ok := m["ver"].(int64)
	if !ok {
		return repo.Commit{}, bad("ver", "expected an integer")
	}
	str := func(field string) (string, error) {
		s, ok := m[field].(string)
		if !ok {
			return "", bad(field, "expected a string")
		}
		return s, nil
	}
	repoS, err := str("repo")
	if err != nil {
		return repo.Commit{}, err
	}
	did, err := syntax.ParseDID(repoS)
	if err != nil {
		return repo.Commit{}, bad("repo", "invalid DID")
	}
	spaceS, err := str("space")
	if err != nil {
		return repo.Commit{}, err
	}
	space, err := syntax.ParseSpaceRef(spaceS)
	if err != nil {
		return repo.Commit{}, bad("space", "invalid space-ref")
	}
	revS, err := str("rev")
	if err != nil {
		return repo.Commit{}, err
	}
	rev, err := syntax.ParseTID(revS)
	if err != nil {
		return repo.Commit{}, bad("rev", "invalid TID")
	}
	data, ok := m["data"].(atdata.Bytes)
	if !ok {
		return repo.Commit{}, bad("data", "expected bytes")
	}
	return repo.Commit{Ver: ver, Repo: did, Space: space, Rev: rev, Data: []byte(data)}, nil
}

// Package verify checks what a Spaces repo host returns, as @atproto/space
// repo-commit.ts and sync/consumer.ts define it: a commit is for the requested
// repo and space under a valid MAC, and a record is the requested one, under a
// valid MAC, with a value that hashes to its CID.
package verify

import (
	"errors"
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/mac"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/repo"
)

// ErrRepo wraps failures other than the MAC itself. MAC failures wrap
// mac.ErrMAC.
var ErrRepo = errors.New("repo verification")

func fail(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRepo, fmt.Sprintf(format, args...))
}

// CommitParams name the requested repo and space and carry the MAC.
type CommitParams struct {
	Space syntax.SpaceRef
	Repo  syntax.DID
	MAC   mac.Params
}

// Commit checks that c is version 1, for the requested repo and space, under
// a valid MAC. Once it passes, c.Data is the author's claim about the repo.
func Commit(c repo.Commit, p CommitParams) error {
	if c.Ver != repo.CommitVersion {
		return fail("unsupported commit version: %d", c.Ver)
	}
	if c.Repo != p.Repo {
		return fail("commit is for another repo: %s", c.Repo)
	}
	if c.Space != p.Space {
		return fail("commit is for another space: %s", c.Space)
	}
	return mac.VerifyCommit(c, p.MAC)
}

// RecordResponse is a getRecord response.
type RecordResponse struct {
	URI   string
	CID   string
	Value map[string]any // Data model, as from encoding.FromLexJSON.
}

// RecordParams name the requested record and carry the MAC.
type RecordParams struct {
	URI string
	MAC mac.Params
}

// Record checks that r is the requested record, under a valid MAC naming its
// URI and CID, and that its value encodes to that CID.
func Record(r RecordResponse, p RecordParams) error {
	if r.URI != p.URI {
		return fail("record is not the one requested: %s", r.URI)
	}
	c, err := ParseRecordCID(r.CID)
	if err != nil {
		return fail("invalid record cid: %s", r.CID)
	}
	if err := mac.VerifyRecord(p.URI, c, p.MAC); err != nil {
		return err
	}
	got, err := encoding.RecordCID(r.Value)
	if err != nil {
		return fail("record value does not encode: %v", err)
	}
	if got != c {
		return fail("record value does not match its cid")
	}
	return nil
}

// maxCIDLength bounds the input, as lex-data parseCid does.
const maxCIDLength = 128

// ParseRecordCID parses a record CID as lex-data parseCid with the cbor flavor
// does, and returns its canonical base32 form. The text is base32 (prefix b)
// or base58btc (prefix z). The CID must be version 1, dag-cbor, with a 32-byte
// SHA-256 digest.
func ParseRecordCID(s string) (syntax.CID, error) {
	if len(s) > maxCIDLength {
		return "", fmt.Errorf("cid is longer than %d characters", maxCIDLength)
	}
	switch {
	case strings.HasPrefix(s, "b"):
		// The base32 decoder upstream is lowercase only.
		if strings.ToLower(s) != s {
			return "", errors.New("base32 cid is not lowercase")
		}
	case strings.HasPrefix(s, "z"):
	default:
		return "", errors.New("cid is not base32 or base58btc")
	}
	c, err := cid.Decode(s)
	if err != nil {
		return "", err
	}
	p := c.Prefix()
	if p.Version != 1 || p.Codec != cid.DagCBOR || p.MhType != multihash.SHA2_256 || p.MhLength != 32 {
		return "", errors.New("cid is not a dag-cbor sha-256 cidv1")
	}
	return syntax.CID(c.String()), nil
}

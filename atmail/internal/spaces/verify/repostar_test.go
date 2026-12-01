package verify

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/internal/spaces/mac"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/star"
	"github.com/shindakun/atmail.network/internal/conformance"
)

type starExpect struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
	Message string `json:"message"`
	Commit  *struct {
		Ver   int64  `json:"ver"`
		Repo  string `json:"repo"`
		Space string `json:"space"`
		Rev   string `json:"rev"`
		Data  string `json:"data"`
	} `json:"commit"`
	Records []struct {
		Collection string `json:"collection"`
		RKey       string `json:"rkey"`
		CID        string `json:"cid"`
	} `json:"records"`
}

// starVerify is the verifyRepoStarFull outcome: a record count, not records.
type starVerify struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
	Message string `json:"message"`
	Records int    `json:"records"`
}

type starRequest struct {
	Space string `json:"space"`
	Repo  string `json:"repo"`
}

type starFile struct {
	Request      starRequest `json:"request"`
	KeyShare     string      `json:"keyShare"`
	SharedSecret string      `json:"sharedSecret"`
	Cases        []struct {
		Name    string                     `json:"name"`
		Archive string                     `json:"archive"`
		Headers map[string]json.RawMessage `json:"headers"`
		Request *starRequest               `json:"request"`
		Expect  struct {
			Read   *starExpect `json:"read"`
			Verify starVerify  `json:"verify"`
		} `json:"expect"`
	} `json:"cases"`
}

// checkClass compares err with an upstream outcome, mapping StarParseError
// to star.ErrParse.
func checkClass(t *testing.T, stage string, err error, want starVerify) {
	t.Helper()
	if want.OK {
		if err != nil {
			t.Fatalf("%s: upstream accepts: %v", stage, err)
		}
		return
	}
	if err == nil {
		t.Fatalf("%s: accepted; upstream %s: %s", stage, want.Error, want.Message)
	}
	var target error
	switch want.Error {
	case "StarParseError":
		target = star.ErrParse
	case "SpaceRepoVerificationError":
		target = ErrRepo
	case "SpaceMacError":
		target = mac.ErrMAC
	default:
		return
	}
	if !errors.Is(err, target) {
		t.Fatalf("%s: got %v; upstream %s: %s", stage, err, want.Error, want.Message)
	}
	// A limit must fail before the frame is read, not at the end of a
	// truncated frame.
	if strings.Contains(want.Message, "exceeds limit") && !strings.Contains(err.Error(), "exceeds limit") {
		t.Fatalf("%s: got %v; upstream: %s", stage, err, want.Message)
	}
}

func readAll(r io.Reader) (*RepoArchive, []RepoRecord, error) {
	a, err := ReadRepo(r)
	if err != nil {
		return nil, nil, err
	}
	var out []RepoRecord
	for {
		rec, err := a.Next()
		if errors.Is(err, io.EOF) {
			return a, out, nil
		}
		if err != nil {
			return nil, nil, err
		}
		out = append(out, rec)
	}
}

func TestRepoSTARVectors(t *testing.T) {
	b, err := conformance.Read("spaces/star.json")
	if err != nil {
		t.Fatal(err)
	}
	var f starFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) == 0 {
		t.Fatal("no star vectors")
	}
	secret := mustHex(t, f.SharedSecret)
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			archive, err := base64.StdEncoding.DecodeString(c.Archive)
			if err != nil {
				t.Fatal(err)
			}
			if c.Expect.Read != nil {
				a, recs, err := readAll(bytes.NewReader(archive))
				r := c.Expect.Read
				checkClass(t, "read", err, starVerify{OK: r.OK, Error: r.Error, Message: r.Message})
				if err == nil {
					want := c.Expect.Read
					got := a.Commit
					if got.Ver != want.Commit.Ver || got.Repo.String() != want.Commit.Repo || got.Space.String() != want.Commit.Space ||
						got.Rev.String() != want.Commit.Rev || hex.EncodeToString(got.Data) != want.Commit.Data {
						t.Fatalf("commit %+v, upstream %+v", got, *want.Commit)
					}
					if len(recs) != len(want.Records) {
						t.Fatalf("%d records, upstream %d", len(recs), len(want.Records))
					}
					for i, r := range recs {
						w := want.Records[i]
						if r.Collection.String() != w.Collection || r.RKey.String() != w.RKey || r.CID.String() != w.CID {
							t.Fatalf("record %d: %+v, upstream %+v", i, r, w)
						}
					}
				}
			}
			req := f.Request
			if c.Request != nil {
				req = *c.Request
			}
			_, recs, err := RepoSTARAll(bytes.NewReader(archive), CommitParams{
				Space: syntax.SpaceRef(req.Space),
				Repo:  syntax.DID(req.Repo),
				MAC:   mac.Params{KeyShare: f.KeyShare, SharedSecret: secret, Header: header(t, c.Headers)},
			})
			checkClass(t, "verify", err, c.Expect.Verify)
			if err == nil && len(recs) != c.Expect.Verify.Records {
				t.Fatalf("verify returned %d records, upstream %d", len(recs), c.Expect.Verify.Records)
			}
		})
	}
}

// The MAC is checked before any record is read: a bad MAC fails even when
// the records would fail too.
func TestRepoSTARChecksMACFirst(t *testing.T) {
	b, err := conformance.Read("spaces/star.json")
	if err != nil {
		t.Fatal(err)
	}
	var f starFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Cases {
		if c.Name != "record-missing" {
			continue
		}
		archive, _ := base64.StdEncoding.DecodeString(c.Archive)
		_, err := RepoSTAR(bytes.NewReader(archive), CommitParams{
			Space: syntax.SpaceRef(f.Request.Space),
			Repo:  syntax.DID(f.Request.Repo),
			MAC:   mac.Params{KeyShare: f.KeyShare, SharedSecret: make([]byte, 32), Header: header(t, c.Headers)},
		})
		if !errors.Is(err, mac.ErrMAC) {
			t.Fatalf("got %v, want a MAC error", err)
		}
		return
	}
	t.Fatal("no record-missing case")
}

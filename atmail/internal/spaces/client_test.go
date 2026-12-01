package spaces

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atdata"
	gocid "github.com/ipfs/go-cid"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/mac"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/repo"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/verify"
)

var ctx = context.Background()

func TestListWriters(t *testing.T) {
	h := newHarness(t)
	page, err := h.client.ListWriters(ctx, space, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	head := h.host.commit(headRev, h.host.headRecords())
	if page.Cursor != "next" || len(page.Writers) != 2 {
		t.Fatalf("page %+v", page)
	}
	w, removed := page.Writers[0], page.Writers[1]
	if w.Repo != writer || w.Removed || w.RepoRev != headRev || !bytes.Equal(w.Data, head.Data) ||
		removed.Repo != "did:web:carol.test" || !removed.Removed {
		t.Fatalf("writers %+v", page.Writers)
	}
	// listWriters goes to the authority, with the authority as audience.
	if a, _ := h.host.audiences.Load("com.atproto.space.listWriters"); a != authority.String() {
		t.Fatalf("audience %v", a)
	}
	h.host.set(faults{badWriterData: true})
	if _, err := h.client.ListWriters(ctx, space, "", 0); !errors.Is(err, ErrMalformed) {
		t.Fatalf("bad data: %v", err)
	}
}

func TestGetRecord(t *testing.T) {
	h := newHarness(t)
	want := h.host.base[0]
	rec, err := h.client.GetRecord(ctx, space, writer, want.collection, want.rkey)
	if err != nil {
		t.Fatal(err)
	}
	if rec.CID != want.cid || rec.URI != string(space)+"/"+string(writer)+"/"+string(want.collection)+"/"+string(want.rkey) {
		t.Fatalf("record %s %s", rec.URI, rec.CID)
	}
	if cid, _ := encoding.RecordCID(rec.Value); cid != want.cid {
		t.Fatal("value does not hash to its CID")
	}
	if a, _ := h.host.audiences.Load("com.atproto.space.getRecord"); a != writer.String() {
		t.Fatalf("audience %v", a)
	}

	hello := h.host.base[1]
	for name, tt := range map[string]struct {
		f    faults
		want error
	}{
		"tampered value": {faults{tamperValue: true}, verify.ErrRepo},
		"other uri":      {faults{wrongURI: true}, verify.ErrRepo},
		"wrong secret":   {faults{wrongSecret: true}, mac.ErrMAC},
	} {
		h.host.set(tt.f)
		if _, err := h.client.GetRecord(ctx, space, writer, hello.collection, hello.rkey); !errors.Is(err, tt.want) {
			t.Errorf("%s: got %v, want %v", name, err, tt.want)
		}
	}
	h.host.set(faults{})
	var rpc *RPCError
	if _, err := h.client.GetRecord(ctx, space, writer, "network.atmail.test", "missing"); !errors.As(err, &rpc) || rpc.Code != "RecordNotFound" {
		t.Fatalf("missing record: %v", err)
	}
}

func TestEachMACRequestUsesAFreshKeyShare(t *testing.T) {
	h := newHarness(t)
	r := h.host.base[0]
	for range 3 {
		if _, err := h.client.GetRecord(ctx, space, writer, r.collection, r.rkey); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	h.host.keyShares.Range(func(any, any) bool { n++; return true })
	if n != 3 {
		t.Fatalf("%d distinct key shares for 3 requests", n)
	}
}

func TestGetRepo(t *testing.T) {
	h := newHarness(t)
	snap, err := h.client.GetRepo(ctx, space, writer)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Commit.Rev != baseRev || len(snap.Records) != len(h.host.base) {
		t.Fatalf("snapshot rev %s, %d records", snap.Commit.Rev, len(snap.Records))
	}
	h.host.set(faults{tamperDigest: true})
	if _, err := h.client.GetRepo(ctx, space, writer); !errors.Is(err, verify.ErrRepo) {
		t.Fatalf("tampered digest: %v", err)
	}
	h.host.set(faults{wrongSecret: true})
	if _, err := h.client.GetRepo(ctx, space, writer); !errors.Is(err, mac.ErrMAC) {
		t.Fatalf("wrong secret: %v", err)
	}
}

func TestResponseLimits(t *testing.T) {
	h := newHarness(t)
	h.client.cfg.MaxJSON, h.client.cfg.MaxSTAR = 4096, 4096
	r := h.host.base[1]
	for _, noLength := range []bool{false, true} {
		h.host.set(faults{oversize: 4096, noLength: noLength})
		if _, err := h.client.GetRecord(ctx, space, writer, r.collection, r.rkey); !errors.Is(err, ErrResponseLimit) {
			t.Errorf("JSON, noLength=%v: %v", noLength, err)
		}
		if _, err := h.client.GetRepo(ctx, space, writer); !errors.Is(err, ErrResponseLimit) {
			t.Errorf("STAR, noLength=%v: %v", noLength, err)
		}
	}
}

func TestSync(t *testing.T) {
	h := newHarness(t)
	snap, err := h.client.GetRepo(ctx, space, writer)
	if err != nil {
		t.Fatal(err)
	}
	base := snap.Baseline()
	before := slices.Clone(base.Records)
	delta, err := h.client.Sync(ctx, space, writer, base)
	if err != nil {
		t.Fatal(err)
	}
	if delta.Commit.Rev != headRev || len(delta.Changes) != len(h.host.ops) {
		t.Fatalf("delta rev %s, %d changes", delta.Commit.Rev, len(delta.Changes))
	}
	if !repo.FromRecords(delta.Baseline.Records).Matches(delta.Commit) || delta.Baseline.Rev != headRev {
		t.Fatal("new baseline does not match the commit")
	}
	if len(delta.Baseline.Records) != len(h.host.base) { // One added, one deleted.
		t.Fatalf("%d records after sync", len(delta.Baseline.Records))
	}
	if !slices.Equal(base.Records, before) {
		t.Fatal("Sync changed the caller's baseline")
	}

	for name, tt := range map[string]struct {
		f     faults
		want  error
		pages int32 // Most page requests the failure may take.
	}{
		"dropped op":      {faults{dropOp: true}, ErrRepoHistoryUnavailable, 2},
		"repeated cursor": {faults{repeatCursor: true}, ErrPaginationLimit, 2},
		"wrong secret":    {faults{wrongSecret: true}, mac.ErrMAC, 1},
	} {
		h.host.set(tt.f)
		start := h.host.requests.Load()
		if _, err := h.client.Sync(ctx, space, writer, base); !errors.Is(err, tt.want) {
			t.Errorf("%s: got %v, want %v", name, err, tt.want)
		}
		if n := h.host.requests.Load() - start; n > tt.pages {
			t.Errorf("%s: %d page requests, at most %d", name, n, tt.pages)
		}
	}
	// A baseline at another revision cannot reach the commit.
	h.host.set(faults{})
	stale := Baseline{Rev: baseRev, Records: base.Records[:1]}
	if _, err := h.client.Sync(ctx, space, writer, stale); !errors.Is(err, ErrRepoHistoryUnavailable) {
		t.Fatalf("stale baseline: %v", err)
	}
}

func TestSyncPageLimit(t *testing.T) {
	h := newHarness(t)
	snap, err := h.client.GetRepo(ctx, space, writer)
	if err != nil {
		t.Fatal(err)
	}
	h.host.set(faults{endlessPages: true})
	start := h.host.requests.Load()
	if _, err := h.client.Sync(ctx, space, writer, snap.Baseline()); !errors.Is(err, ErrPaginationLimit) {
		t.Fatalf("got %v", err)
	}
	if n := h.host.requests.Load() - start; n != MaxPages {
		t.Fatalf("%d page requests, want %d", n, MaxPages)
	}
}

func TestGetBlob(t *testing.T) {
	h := newHarness(t)
	cid, err := encoding.BlobCID(h.host.blob)
	if err != nil {
		t.Fatal(err)
	}
	c, err := gocid.Decode(cid.String())
	if err != nil {
		t.Fatal(err)
	}
	blob := atdata.Blob{Ref: atdata.CIDLink(c), MimeType: "text/plain", Size: int64(len(h.host.blob))}
	got, err := h.client.GetBlob(ctx, space, writer, blob, 1<<20)
	if err != nil || !bytes.Equal(got, h.host.blob) {
		t.Fatalf("blob %q, %v", got, err)
	}
	if _, err := h.client.GetBlob(ctx, space, writer, blob, blob.Size-1); !errors.Is(err, ErrResponseLimit) {
		t.Fatalf("maxBytes under size: %v", err)
	}
	h.host.set(faults{wrongBlob: true})
	if _, err := h.client.GetBlob(ctx, space, writer, blob, 1<<20); err == nil {
		t.Fatal("accepted other bytes")
	}
}

func TestRPCErrors(t *testing.T) {
	h := newHarness(t)
	r := h.host.base[0]
	h.host.set(faults{status: http.StatusTooManyRequests, code: "RateLimitExceeded", retryAfter: "7"})
	var rpc *RPCError
	if _, err := h.client.GetRecord(ctx, space, writer, r.collection, r.rkey); !errors.As(err, &rpc) ||
		rpc.Status != 429 || rpc.Code != "RateLimitExceeded" || rpc.RetryAfter != 7*time.Second {
		t.Fatalf("got %v", err)
	}
	date := h.now.Add(30 * time.Second).UTC().Format(http.TimeFormat)
	h.host.set(faults{status: http.StatusServiceUnavailable, code: "Busy", retryAfter: date})
	if _, err := h.client.GetRecord(ctx, space, writer, r.collection, r.rkey); !errors.As(err, &rpc) || rpc.RetryAfter != 30*time.Second {
		t.Fatalf("date Retry-After: %v", err)
	}
	h.host.set(faults{redirect: true})
	if _, err := h.client.GetRecord(ctx, space, writer, r.collection, r.rkey); !errors.As(err, &rpc) || rpc.Status != http.StatusFound {
		t.Fatalf("redirect: %v", err)
	}
}

func TestGrants(t *testing.T) {
	h := newHarness(t)
	r := h.host.base[0]
	read := func() error {
		_, err := h.client.GetRecord(ctx, space, writer, r.collection, r.rkey)
		return err
	}
	for range 3 {
		if err := read(); err != nil {
			t.Fatal(err)
		}
	}
	if n := h.granter.calls.Load(); n != 1 {
		t.Fatalf("%d grants for 3 reads", n)
	}
	// With 10 s or less left, the grant is renewed.
	h.now = h.now.Add(590 * time.Second)
	if err := read(); err != nil || h.granter.calls.Load() != 2 {
		t.Fatalf("near expiry: %v, %d grants", err, h.granter.calls.Load())
	}
	// JwtExpired and CredentialRevoked drop the grant; other errors keep it.
	for _, code := range []string{"JwtExpired", "CredentialRevoked", "RecordNotFound"} {
		h.host.set(faults{status: http.StatusUnauthorized, code: code})
		_ = read()
		h.host.set(faults{})
		before := h.granter.calls.Load()
		if err := read(); err != nil {
			t.Fatal(err)
		}
		renewed := h.granter.calls.Load() != before
		if renewed != (code != "RecordNotFound") {
			t.Errorf("%s: renewed %v", code, renewed)
		}
	}
}

func TestGrantMustBindItsKey(t *testing.T) {
	h := newHarness(t)
	h.granter.wrongKey = true
	r := h.host.base[0]
	if _, err := h.client.GetRecord(ctx, space, writer, r.collection, r.rkey); err == nil || !strings.Contains(err.Error(), "bound to") {
		t.Fatalf("got %v", err)
	}
	if n := h.host.requests.Load(); n != 0 {
		t.Fatalf("sent %d requests with a mismatched grant", n)
	}
}

func TestNewRequiresDependencies(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("New accepted an empty Config")
	}
}

// The writer must publish a KEM key for MAC reads.
func TestMissingKEMKey(t *testing.T) {
	h := newHarness(t)
	if _, err := h.client.GetRecord(ctx, space, authority, "network.atmail.test", "x"); err == nil {
		t.Fatal("read without a KEM key")
	}
}

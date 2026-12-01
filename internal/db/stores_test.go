package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail"
	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/internal/conformance"
)

func open(t *testing.T) *DB {
	t.Helper()
	d, err := Open(context.Background(), filepath.Join(t.TempDir(), "atmaild.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

var alice = Account{
	ID: "alice", DID: "did:web:alice.test",
	Mailbox: "at:space/did:web:alice.test/network.atmail.mailbox/incoming",
	Store:   "at:space/did:web:alice.test/network.atmail.store/self",
}

func TestReopenKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "atmaild.db")
	ctx := context.Background()
	d, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.PutAccount(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if err := d.SetSender(ctx, "alice", "did:web:bob.test", SenderKnown); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	d, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if s, err := d.SenderStatus(ctx, "alice", "did:web:bob.test"); err != nil || s != SenderKnown {
		t.Fatalf("after reopen: %q, %v", s, err)
	}
}

func TestSenders(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	if err := d.SetSender(ctx, "alice", "did:web:x.test", SenderKnown); err == nil {
		t.Fatal("sender for an unknown account")
	}
	_ = d.PutAccount(ctx, alice)
	if s, err := d.SenderStatus(ctx, "alice", "did:web:x.test"); err != nil || s != "" {
		t.Fatalf("unrecorded: %q, %v", s, err)
	}
	for _, st := range []string{SenderScreened, SenderBlocked} {
		if err := d.SetSender(ctx, "alice", "did:web:x.test", st); err != nil {
			t.Fatal(err)
		}
		if s, _ := d.SenderStatus(ctx, "alice", "did:web:x.test"); s != st {
			t.Fatalf("got %q, want %q", s, st)
		}
	}
	if err := d.SetSender(ctx, "alice", "did:web:x.test", "trusted"); err == nil {
		t.Fatal("accepted an unknown status")
	}
}

func TestProgressAndMirrors(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	p := d.Progress()
	if got, err := p.LoadProgress(ctx, alice.Mailbox); err != nil || got != nil {
		t.Fatalf("empty: %+v, %v", got, err)
	}
	// Before a pass completes, the cursor is empty and the time is zero.
	first := &atmail.MailboxProgress{Version: 1, Mailbox: alice.Mailbox, Store: alice.Store, Writers: map[syntax.DID]syntax.TID{"did:web:bob.test": "3mbcq3p7ad42c"}}
	if err := p.SaveProgress(ctx, first); err != nil {
		t.Fatal(err)
	}
	if got, err := p.LoadProgress(ctx, alice.Mailbox); err != nil || got.SpaceCursor != "" || !got.LastSyncedAt.IsZero() || len(got.Writers) != 1 {
		t.Fatalf("partial progress: %+v, %v", got, err)
	}
	want := &atmail.MailboxProgress{
		Version: 1, Mailbox: alice.Mailbox, Store: alice.Store, SpaceCursor: "3mbcq3p7ad42b",
		LastSyncedAt: time.Unix(1795000000, 0).UTC(), Writers: map[syntax.DID]syntax.TID{"did:web:bob.test": "3mbcq3p7ad42c"},
	}
	for range 2 {
		if err := p.SaveProgress(ctx, want); err != nil {
			t.Fatal(err)
		}
	}
	got, err := p.LoadProgress(ctx, alice.Mailbox)
	if err != nil || got.SpaceCursor != want.SpaceCursor || !got.LastSyncedAt.Equal(want.LastSyncedAt) || got.Writers["did:web:bob.test"] != "3mbcq3p7ad42c" {
		t.Fatalf("progress %+v, %v", got, err)
	}
	m := &atmail.Mirror{Rev: "3mbcq3p7ad42c", Records: []atmail.MirrorRecord{{Collection: "network.atmail.delivery", RKey: "k", CID: "bafyreidefdycgbfy3oglcb6ism3eqhyp5llsrpzxjsuac2gsy4mtrtx244"}}}
	if err := p.SaveMirror(ctx, alice.Mailbox, "did:web:bob.test", m); err != nil {
		t.Fatal(err)
	}
	gm, err := p.LoadMirror(ctx, alice.Mailbox, "did:web:bob.test")
	if err != nil || gm.Rev != m.Rev || len(gm.Records) != 1 || gm.Records[0] != m.Records[0] {
		t.Fatalf("mirror %+v, %v", gm, err)
	}
	if none, err := p.LoadMirror(ctx, alice.Mailbox, "did:web:carol.test"); err != nil || none != nil {
		t.Fatalf("absent mirror %+v, %v", none, err)
	}
}

func TestSendRequests(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	_ = d.PutAccount(ctx, alice)
	req := SendRequest{Account: "alice", ID: "5d6c8d3a-7b1e-4f7a-9d2c-1a2b3c4d5e6f", Fingerprint: "fp", Input: `{"to":["bob"]}`}
	got, created, err := d.CreateRequest(ctx, req)
	if err != nil || !created || got.State != StateSending {
		t.Fatalf("create: %+v, %v, %v", got, created, err)
	}
	if _, created, err := d.CreateRequest(ctx, req); err != nil || created {
		t.Fatalf("retry: %v, %v", created, err)
	}
	other := req
	other.Fingerprint = "different"
	if _, _, err := d.CreateRequest(ctx, other); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict: %v", err)
	}

	raw, err := conformance.Read("records/envelope.json")
	if err != nil {
		t.Fatal(err)
	}
	env, err := encoding.FromLexJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	envCID, err := encoding.RecordCID(env)
	if err != nil {
		t.Fatal(err)
	}
	cp := &atmail.SendCheckpoint{Version: 1, Store: alice.Store}
	cp.Prepared.Envelope, cp.Prepared.EnvelopeCID, cp.Prepared.RecordKey = env, envCID, "k"
	got.State, got.Error, got.Checkpoint = StateFailed, "Sending paused.", cp
	if err := d.UpdateRequest(ctx, got); err != nil {
		t.Fatal(err)
	}
	back, err := d.Request(ctx, "alice", req.ID)
	if err != nil || back.State != StateFailed || back.Error != "Sending paused." || back.Checkpoint == nil || back.Checkpoint.Store != alice.Store || back.Checkpoint.Prepared.EnvelopeCID != envCID {
		t.Fatalf("after update %+v, %v", back, err)
	}
	back.State, back.RecordKey, back.Error, back.Checkpoint = StateSent, "abc", "", nil
	if err := d.UpdateRequest(ctx, back); err != nil {
		t.Fatal(err)
	}
	done, _ := d.Request(ctx, "alice", req.ID)
	if done.State != StateSent || done.RecordKey != "abc" || done.Error != "" || done.Checkpoint != nil {
		t.Fatalf("sent %+v", done)
	}
	if _, err := d.Request(ctx, "bob", req.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("other account: %v", err)
	}

	d.now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	if n, err := d.ExpireRequests(ctx, 7*24*time.Hour); err != nil || n != 1 {
		t.Fatalf("expire: %d, %v", n, err)
	}
}

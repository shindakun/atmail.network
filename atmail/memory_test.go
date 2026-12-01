package atmail

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/internal/spaces"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/repo"
	"github.com/shindakun/atmail.network/atmail/internal/spaces/verify"
)

var errInjected = errors.New("injected failure")

// network is a shared memory world: mailboxes and stores by space.
type network struct {
	declarations map[syntax.DID]Recipient
	records      map[string]map[string]Snapshot // space/repo -> collection/rkey -> record
	blobs        map[string][]byte
	creates      int // createRecord calls that published a delivery

	clock   uint64                // revision counter
	revs    map[string]syntax.TID // space/repo -> latest revision
	ops     map[string][]loggedOp // space/repo -> op log
	noOps   bool                  // repoDelta reports history unavailable
	fetches map[string]int        // space/repo -> repo requests
}

type loggedOp struct {
	rev syntax.TID
	op  repo.Op
}

func newNetwork() *network {
	return &network{declarations: map[syntax.DID]Recipient{}, records: map[string]map[string]Snapshot{}, blobs: map[string][]byte{},
		clock: 1 << 40, revs: map[string]syntax.TID{}, ops: map[string][]loggedOp{}, fetches: map[string]int{}}
}

func (n *network) repo(space syntax.SpaceRef, did syntax.DID) map[string]Snapshot {
	k := space.String() + "/" + did.String()
	if n.records[k] == nil {
		n.records[k] = map[string]Snapshot{}
	}
	return n.records[k]
}

// memAdapter is one account's view of the network. fail names a step to fail
// once: publish-before, publish-after-attempt, publish-lost-response,
// commit-before, commit-lost-response.
type memAdapter struct {
	n     *network
	did   syntax.DID
	store syntax.SpaceRef
	fail  map[string]bool
}

func (a *memAdapter) trip(step string) bool {
	if a.fail[step] {
		delete(a.fail, step)
		return true
	}
	return false
}

func (a *memAdapter) resolveHandle(context.Context, string) (syntax.DID, error) {
	return "", &Error{Code: CodeHandleMismatch}
}

func (a *memAdapter) discover(_ context.Context, did syntax.DID) (Recipient, error) {
	r, ok := a.n.declarations[did]
	if !ok {
		return Recipient{}, &Error{Code: CodeAtmailUnavailable}
	}
	return r, nil
}

func (a *memAdapter) put(space syntax.SpaceRef, coll, rkey string, v map[string]any) {
	c, _ := cidOf(v)
	r := a.n.repo(space, a.did)
	prev := r[coll+"/"+rkey].CID
	r[coll+"/"+rkey] = Snapshot{RecordKey: rkey, CID: c, Value: v}
	key := space.String() + "/" + a.did.String()
	a.n.clock++
	rev := syntax.NewTIDFromInteger(a.n.clock)
	a.n.revs[key] = rev
	a.n.ops[key] = append(a.n.ops[key], loggedOp{rev: rev, op: repo.Op{Collection: syntax.NSID(coll), RKey: syntax.RecordKey(rkey), CID: c, Prev: prev}})
}

// listWriters lists every repo in the mailbox, ordered by its latest
// revision, which serves as the space revision.
func (a *memAdapter) listWriters(_ context.Context, box syntax.SpaceRef, cursor string) (*spaces.WritersPage, error) {
	var ws []spaces.Writer
	for key, rev := range a.n.revs {
		i := strings.LastIndex(key, "/did:")
		if i < 0 || key[:i] != box.String() {
			continue
		}
		did := key[i+len("/did:"):]
		if cursor != "" && rev.String() <= cursor {
			continue
		}
		ws = append(ws, spaces.Writer{Repo: syntax.DID("did:" + did), RepoRev: rev, SpaceRev: rev})
	}
	slices.SortFunc(ws, func(x, y spaces.Writer) int { return strings.Compare(x.SpaceRev.String(), y.SpaceRev.String()) })
	return &spaces.WritersPage{Writers: ws}, nil
}

func (a *memAdapter) repoSnapshot(_ context.Context, box syntax.SpaceRef, writer syntax.DID) (*spaces.Snapshot, error) {
	key := box.String() + "/" + writer.String()
	a.n.fetches[key]++
	rev, ok := a.n.revs[key]
	if !ok {
		return nil, errRepoNotFound
	}
	snap := &spaces.Snapshot{Commit: repo.Commit{Rev: rev}}
	for k, r := range a.n.repo(box, writer) {
		coll, rkey, _ := strings.Cut(k, "/")
		b, err := encoding.Encode(r.Value)
		if err != nil {
			return nil, err
		}
		snap.Records = append(snap.Records, verify.RepoRecord{Collection: syntax.NSID(coll), RKey: syntax.RecordKey(rkey), CID: r.CID, Bytes: b})
	}
	return snap, nil
}

func (a *memAdapter) repoDelta(_ context.Context, box syntax.SpaceRef, writer syntax.DID, base spaces.Baseline) (*spaces.Delta, error) {
	key := box.String() + "/" + writer.String()
	a.n.fetches[key]++
	if a.n.noOps {
		return nil, spaces.ErrRepoHistoryUnavailable
	}
	d := &spaces.Delta{Commit: repo.Commit{Rev: a.n.revs[key]}, Baseline: spaces.Baseline{Rev: a.n.revs[key]}}
	for _, l := range a.n.ops[key] {
		if l.rev > base.Rev {
			d.Changes = append(d.Changes, spaces.Change{Collection: l.op.Collection, RKey: l.op.RKey, CID: l.op.CID})
		}
	}
	return d, nil
}

func (a *memAdapter) get(space syntax.SpaceRef, did syntax.DID, coll, rkey string) (Snapshot, bool) {
	s, ok := a.n.repo(space, did)[coll+"/"+rkey]
	return s, ok
}

func (a *memAdapter) publishDelivery(_ context.Context, d PreparedDelivery, blobs []AttachmentData) (Publication, error) {
	key, _ := bookkeepingKey(d.URI)
	if s, ok := a.get(a.store, a.did, collPublished, key); ok {
		return Publication{URI: d.URI, CID: d.CID, ConfirmedAt: str(s.Value["confirmedAt"])}, nil
	}
	_, attempted := a.get(a.store, a.did, collAttempt, key)
	remote, present := a.get(d.Recipient.Mailbox, a.did, collDelivery, d.RecordKey)
	if present && remote.CID != d.CID {
		return Publication{}, &Error{Code: CodePublicationMismatch}
	}
	if !present {
		if attempted {
			return Publication{}, &Error{Code: CodePublicationUncertain}
		}
		if a.trip("publish-before") {
			return Publication{}, errInjected
		}
		for _, b := range blobs {
			a.n.blobs[b.Blob.Ref.String()] = b.Bytes
		}
		a.put(a.store, collAttempt, key, map[string]any{"$type": collAttempt, "version": int64(1), "uri": d.URI, "cid": d.CID.String()})
		if a.trip("publish-after-attempt") {
			return Publication{}, errInjected
		}
		a.put(d.Recipient.Mailbox, collDelivery, d.RecordKey, d.Value)
		a.n.creates++
		if a.trip("publish-lost-response") {
			return Publication{}, errInjected
		}
	}
	pub := Publication{URI: d.URI, CID: d.CID, ConfirmedAt: "2026-11-28T18:00:01.000Z"}
	a.put(a.store, collPublished, key, map[string]any{"$type": collPublished, "version": int64(1), "uri": pub.URI, "cid": pub.CID.String(), "confirmedAt": pub.ConfirmedAt})
	return pub, nil
}

func (a *memAdapter) getDelivery(_ context.Context, uri string) (*AuthenticatedDelivery, error) {
	box, writer, rkey, err := parseDeliveryURI(uri)
	if err != nil {
		return nil, err
	}
	s, ok := a.get(box, writer, collDelivery, rkey)
	if !ok {
		return nil, &Error{Code: CodeDeliveryNotFound}
	}
	return &AuthenticatedDelivery{URI: uri, CID: s.CID, Value: s.Value}, nil
}

func (a *memAdapter) readBlob(_ context.Context, b atdata.Blob, _ syntax.SpaceRef, _ syntax.DID, maxBytes int64) ([]byte, error) {
	data, ok := a.n.blobs[b.Ref.String()]
	if !ok || int64(len(data)) > maxBytes {
		return nil, errors.New("blob unavailable")
	}
	return data, nil
}

func (a *memAdapter) getMail(_ context.Context, s Store, key string) (MailSnapshot, error) {
	rows := map[string]Snapshot{}
	for _, coll := range []string{collMail, collState, collRetention} {
		if r, ok := a.get(s.Space, s.OwnerDID, coll, key); ok {
			rows[coll] = r
		}
	}
	return mailFromRows(rows)
}

func (a *memAdapter) storePairs(_ context.Context, s Store) ([]PairSnapshot, error) {
	rows := map[string]map[string]Snapshot{}
	for k, r := range a.n.repo(s.Space, s.OwnerDID) {
		coll, _, _ := strings.Cut(k, "/")
		if coll != collMail && coll != collState && coll != collRetention {
			continue
		}
		if rows[r.RecordKey] == nil {
			rows[r.RecordKey] = map[string]Snapshot{}
		}
		rows[r.RecordKey][coll] = r
	}
	return pairsFromRows(rows)
}

func (a *memAdapter) commit(_ context.Context, plan *storePlan, blobs []AttachmentData) error {
	for _, c := range plan.checks {
		if c.expected != "" {
			return ErrSpacesCasUnavailable
		}
		if _, ok := a.get(plan.store.Space, plan.store.OwnerDID, c.collection, c.recordKey); ok {
			return &Error{Code: CodeWriteConflict}
		}
	}
	for _, need := range plan.requiredBlobs {
		if !slices.ContainsFunc(blobs, func(b AttachmentData) bool { return b.Blob.Ref.String() == need.Ref.String() }) {
			return &Error{Code: CodeMissingBlob}
		}
	}
	if a.trip("commit-before") {
		return errInjected
	}
	for _, w := range plan.writes {
		a.put(plan.store.Space, str(w.value["$type"]), w.recordKey, w.value)
	}
	if s := plan.suppression; s != nil {
		key, _ := mailKey(s.sender, s.messageID)
		a.put(plan.store.Space, collRetention, key, map[string]any{"$type": collRetention, "version": int64(1), "status": "retained"})
	}
	if a.trip("commit-lost-response") {
		return errInjected
	}
	return nil
}

type fakeSession struct{ did syntax.DID }

func (s fakeSession) DID() syntax.DID                          { return s.did }
func (s fakeSession) Do(*http.Request) (*http.Response, error) { return nil, errors.New("no network") }

type memCheckpoints struct{ saved []*SendCheckpoint }

func (m *memCheckpoints) SaveCheckpoint(_ context.Context, cp *SendCheckpoint) error {
	m.saved = append(m.saved, cp)
	return nil
}

type world struct {
	n          *network
	alice, bob *Client
	aliceAd    *memAdapter
}

func newWorld(t *testing.T) *world {
	t.Helper()
	n := newNetwork()
	n.declarations[bob] = recipient(bob, bobBox)
	n.declarations[carol] = recipient(carol, carolBox)
	aliceBox := syntax.SpaceRef("at:space/did:example:alice/network.atmail.mailbox/incoming")
	n.declarations[alice] = recipient(alice, aliceBox)
	now := func() time.Time { return t0 }
	aliceAd := &memAdapter{n: n, did: alice, store: aliceSt, fail: map[string]bool{}}
	ac, err := newClient(Config{Session: fakeSession{alice}, Mailbox: aliceBox, Store: aliceSt, Checkpoints: &memCheckpoints{}, Now: now}, aliceAd)
	if err != nil {
		t.Fatal(err)
	}
	bc, err := newClient(Config{Session: fakeSession{bob}, Mailbox: bobBox, Store: bobSt, Now: now}, &memAdapter{n: n, did: bob, store: bobSt, fail: map[string]bool{}})
	if err != nil {
		t.Fatal(err)
	}
	return &world{n: n, alice: ac, bob: bc, aliceAd: aliceAd}
}

var message = ComposeInput{
	To:          []string{"did:example:bob"},
	Bcc:         []string{"did:example:carol"},
	Subject:     "Meeting notes",
	Text:        "Here are the **notes**.",
	Attachments: []AttachmentInput{{Name: "notes.txt", MimeType: "text/plain", Bytes: []byte("Discuss the prototype")}},
}

func deliveryFor(t *testing.T, w *world, did syntax.DID, box syntax.SpaceRef) string {
	t.Helper()
	for k := range w.n.repo(box, alice) {
		return string(box) + "/" + alice.String() + "/" + k
	}
	t.Fatalf("no delivery for %s", did)
	return ""
}

func TestSendAndReceive(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	sent, err := w.alice.Send(ctx, message, SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sent.Suppressed || w.n.creates != 2 {
		t.Fatalf("sent %+v, %d publications", sent, w.n.creates)
	}
	// Alice's copy is in her store with its retention marker.
	snap, err := w.aliceAd.getMail(ctx, w.alice.store, sent.RecordKey)
	if err != nil || snap.Kind != MailPresent || snap.Pair.State.Value["placement"] != "outbox" {
		t.Fatalf("copy %+v, %v", snap, err)
	}
	if _, ok := w.aliceAd.get(aliceSt, alice, collRetention, sent.RecordKey); !ok {
		t.Fatal("no retention marker for the copy")
	}

	uri := deliveryFor(t, w, bob, bobBox)
	got, err := w.bob.Receive(ctx, uri, ReceiveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != Received || got.Pair.RecordKey != sent.RecordKey || obj(got.Pair.Mail["received"])["deliveryUri"] != uri {
		t.Fatalf("receive %+v", got)
	}
	again, err := w.bob.Receive(ctx, uri, ReceiveOptions{})
	if err != nil || again.Status != Duplicate {
		t.Fatalf("second receive %+v, %v", again, err)
	}
	// Alice cannot import a delivery from Bob's mailbox.
	if _, err := w.alice.Receive(ctx, uri, ReceiveOptions{}); CodeOf(err) != CodeMailboxAuthorityMismatch {
		t.Fatalf("foreign mailbox: %v", err)
	}
}

func TestReceiveAfterDeletion(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	sent, err := w.alice.Send(ctx, message, SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	bobAd := w.bob.ad.(*memAdapter)
	bobAd.put(bobSt, collRetention, sent.RecordKey, map[string]any{"$type": collRetention, "version": int64(1), "status": "deleted"})
	got, err := w.bob.Receive(ctx, deliveryFor(t, w, bob, bobBox), ReceiveOptions{})
	if err != nil || got.Status != AlreadyDeleted {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, ok := bobAd.get(bobSt, bob, collMail, sent.RecordKey); ok {
		t.Fatal("recreated deleted mail")
	}
}

// A failure at each step stops the send; resuming finishes it without a
// second publication.
func TestResumeAfterFailure(t *testing.T) {
	for _, step := range []string{"publish-before", "publish-lost-response"} {
		t.Run(step, func(t *testing.T) {
			w := newWorld(t)
			w.aliceAd.fail[step] = true
			_, err := w.alice.Send(context.Background(), message, SendOptions{})
			var se *SendError
			if !errors.As(err, &se) || !errors.Is(err, errInjected) {
				t.Fatalf("got %v", err)
			}
			sent, err := w.alice.ResumeSend(context.Background(), se.Checkpoint, SendOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if w.n.creates != 2 || sent.RecordKey != se.Checkpoint.Prepared.RecordKey {
				t.Fatalf("%d publications", w.n.creates)
			}
		})
	}
}

// After an attempt with no remote record, the outcome is unknown: never
// publish again.
func TestPublicationUncertain(t *testing.T) {
	w := newWorld(t)
	w.aliceAd.fail["publish-after-attempt"] = true
	_, err := w.alice.Send(context.Background(), message, SendOptions{})
	var se *SendError
	if !errors.As(err, &se) {
		t.Fatal(err)
	}
	_, err = w.alice.ResumeSend(context.Background(), se.Checkpoint, SendOptions{})
	if CodeOf(err) != CodePublicationUncertain || w.n.creates != 0 {
		t.Fatalf("got %v, %d publications", err, w.n.creates)
	}
}

// A lost commit response with the copy absent is never retried blindly.
func TestUncertainCopySave(t *testing.T) {
	w := newWorld(t)
	w.aliceAd.fail["commit-before"] = true
	_, err := w.alice.Send(context.Background(), message, SendOptions{})
	var se *SendError
	if !errors.As(err, &se) || !se.Checkpoint.CopySaveAttempted {
		t.Fatalf("got %v", err)
	}
	_, err = w.alice.ResumeSend(context.Background(), se.Checkpoint, SendOptions{})
	if CodeOf(err) != CodeUncertainCopySave {
		t.Fatalf("got %v", err)
	}
}

// A lost commit response with the copy present completes.
func TestCopySavedButResponseLost(t *testing.T) {
	w := newWorld(t)
	w.aliceAd.fail["commit-lost-response"] = true
	_, err := w.alice.Send(context.Background(), message, SendOptions{})
	var se *SendError
	if !errors.As(err, &se) {
		t.Fatal(err)
	}
	sent, err := w.alice.ResumeSend(context.Background(), se.Checkpoint, SendOptions{})
	if err != nil || sent.Suppressed {
		t.Fatalf("got %+v, %v", sent, err)
	}
}

func TestCheckpointValidation(t *testing.T) {
	w := newWorld(t)
	w.aliceAd.fail["publish-before"] = true
	_, err := w.alice.Send(context.Background(), message, SendOptions{})
	var se *SendError
	if !errors.As(err, &se) {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		mutate func(*SendCheckpoint)
		code   Code
	}{
		"version":      {func(c *SendCheckpoint) { c.Version = 2 }, CodeUnsupportedCheckpoint},
		"store":        {func(c *SendCheckpoint) { c.Store = bobSt }, CodeCheckpointStoreMismatch},
		"missing blob": {func(c *SendCheckpoint) { c.Blobs = nil }, CodeAttachmentCoverage},
		"wrong bytes": {func(c *SendCheckpoint) {
			c.Blobs = []AttachmentData{{Blob: c.Blobs[0].Blob, Bytes: []byte("other bytes here!!!!!")}}
		}, CodeBlobCidMismatch},
		"save without copy": {func(c *SendCheckpoint) { c.CopySaveAttempted = true }, CodeInvalidCheckpoint},
	} {
		t.Run(name, func(t *testing.T) {
			cp := *se.Checkpoint
			tt.mutate(&cp)
			_, err := w.alice.ResumeSend(context.Background(), &cp, SendOptions{})
			if CodeOf(err) != tt.code {
				t.Fatalf("got %v, want %s", err, tt.code)
			}
		})
	}
}

func TestSendToUndeclared(t *testing.T) {
	w := newWorld(t)
	_, err := w.alice.Send(context.Background(), ComposeInput{To: []string{"did:example:nobody"}}, SendOptions{})
	if CodeOf(err) != CodeAtmailUnavailable {
		t.Fatalf("got %v", err)
	}
	_, err = w.alice.Send(context.Background(), ComposeInput{To: []string{"someone.example"}}, SendOptions{})
	if CodeOf(err) != CodeHandleMismatch {
		t.Fatalf("handle: %v", err)
	}
}

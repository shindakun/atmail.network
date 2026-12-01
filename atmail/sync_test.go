package atmail

import (
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

func (w *threadWorld) mailFrom(t *testing.T, c *Client, to syntax.DID, subject string) {
	t.Helper()
	w.send(t, c, ComposeInput{To: []string{to.String()}, Subject: subject, Text: subject}, SendOptions{})
}

func (w *threadWorld) fetches(box syntax.SpaceRef, writer syntax.DID) int {
	return w.n.fetches[box.String()+"/"+writer.String()]
}

func syncOK(t *testing.T, c *Client, opts SyncOptions) *SyncResult {
	t.Helper()
	r, err := c.SyncMailbox(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSyncMailbox(t *testing.T) {
	w := newThreadWorld(t)
	w.mailFrom(t, w.alice, bob, "one")
	w.mailFrom(t, w.alice, bob, "two")
	r := syncOK(t, w.bob, SyncOptions{})
	if r.Received != 2 || r.Rejected != 0 {
		t.Fatalf("first pass %+v", r)
	}
	inbox, _ := w.bob.ListMail(context.Background(), ListMailOptions{})
	if len(inbox.Items) != 2 {
		t.Fatalf("inbox has %d", len(inbox.Items))
	}

	// Nothing changed: no repo requests.
	before := w.fetches(bobBox, alice)
	if r := syncOK(t, w.bob, SyncOptions{}); r.Received != 0 || w.fetches(bobBox, alice) != before {
		t.Fatalf("idle pass %+v, %d fetches", r, w.fetches(bobBox, alice)-before)
	}

	// A new message imports by ops from the mirror.
	w.mailFrom(t, w.alice, bob, "three")
	if r := syncOK(t, w.bob, SyncOptions{}); r.Received != 1 || r.Duplicates != 0 {
		t.Fatalf("ops pass %+v", r)
	}

	// Without history the pass falls back to a snapshot; old mail dedupes.
	w.n.noOps = true
	w.mailFrom(t, w.alice, bob, "four")
	if r := syncOK(t, w.bob, SyncOptions{}); r.Received != 1 || r.Duplicates != 3 {
		t.Fatalf("snapshot pass %+v", r)
	}
}

func TestSyncSkipsRejected(t *testing.T) {
	w := newThreadWorld(t)
	w.mailFrom(t, w.alice, bob, "good")
	// Carol writes a delivery that is not valid Atmail.
	carolAd := w.carol.ad.(*memAdapter)
	carolAd.put(bobBox, collDelivery, newUUID(), map[string]any{"$type": collDelivery, "version": int64(1)})
	var rejected []string
	r := syncOK(t, w.bob, SyncOptions{OnRejected: func(uri string, _ error) { rejected = append(rejected, uri) }})
	if r.Received != 1 || r.Rejected != 1 || len(rejected) != 1 {
		t.Fatalf("result %+v, rejected %v", r, rejected)
	}
}

func TestSyncAdmission(t *testing.T) {
	w := newThreadWorld(t)
	w.mailFrom(t, w.alice, bob, "from a contact")
	w.mailFrom(t, w.carol, bob, "from a stranger")
	known := map[syntax.DID]bool{alice: true}
	w.bob.cfg.Admission = Admission{Known: func(_ context.Context, d syntax.DID) (bool, error) { return known[d], nil }}
	var screened []syntax.DID
	r := syncOK(t, w.bob, SyncOptions{OnScreened: func(d syntax.DID) { screened = append(screened, d) }})
	if r.Received != 1 || r.Screened != 1 || len(screened) != 1 || screened[0] != carol {
		t.Fatalf("result %+v, screened %v", r, screened)
	}
	// Screening makes no request to the stranger's repo.
	if n := w.fetches(bobBox, carol); n != 0 {
		t.Fatalf("%d requests to a screened repo", n)
	}
	// Accepting the sender and running a full pass imports the mail.
	known[carol] = true
	if r := syncOK(t, w.bob, SyncOptions{Full: true}); r.Received != 1 || r.Duplicates != 1 {
		t.Fatalf("after accept %+v", r)
	}

	// A blocked writer is skipped without requests.
	w2 := newThreadWorld(t)
	w2.mailFrom(t, w2.carol, bob, "spam")
	w2.bob.cfg.Admission = Admission{Blocked: func(_ context.Context, d syntax.DID) (bool, error) { return d == carol, nil }}
	if r := syncOK(t, w2.bob, SyncOptions{}); r.Blocked != 1 || r.Received != 0 || w2.fetches(bobBox, carol) != 0 {
		t.Fatalf("blocked %+v", r)
	}
}

// The writer budget bounds one pass; the next pass continues.
func TestSyncWriterBudget(t *testing.T) {
	w := newThreadWorld(t)
	w.mailFrom(t, w.alice, bob, "a")
	w.mailFrom(t, w.carol, bob, "c")
	w.bob.cfg.Admission = Admission{WriterBudget: 1}
	r := syncOK(t, w.bob, SyncOptions{})
	if !r.Incomplete || r.Received != 1 {
		t.Fatalf("first pass %+v", r)
	}
	r = syncOK(t, w.bob, SyncOptions{})
	if r.Incomplete || r.Received != 1 {
		t.Fatalf("second pass %+v", r)
	}
	if r := syncOK(t, w.bob, SyncOptions{}); r.Received != 0 || r.Incomplete {
		t.Fatalf("third pass %+v", r)
	}
}

// Progress in a shared store survives a new client.
func TestSyncResumesFromProgress(t *testing.T) {
	w := newThreadWorld(t)
	w.mailFrom(t, w.alice, bob, "a")
	shared := newMemoryProgress()
	w.bob.cfg.Progress, w.bob.cfg.Mirrors = shared, shared
	syncOK(t, w.bob, SyncOptions{})
	next, err := newClient(Config{Session: fakeSession{bob}, Mailbox: bobBox, Store: bobSt, Progress: shared, Mirrors: shared, Now: w.bob.cfg.Now}, w.bob.ad)
	if err != nil {
		t.Fatal(err)
	}
	before := w.fetches(bobBox, alice)
	if r := syncOK(t, next, SyncOptions{}); r.Received != 0 || w.fetches(bobBox, alice) != before {
		t.Fatalf("restarted pass %+v", r)
	}
	p, _ := shared.LoadProgress(context.Background(), bobBox)
	if p.SpaceCursor == "" || p.Writers[alice] == "" {
		t.Fatalf("progress %+v", p)
	}
}

func TestSyncInProgress(t *testing.T) {
	w := newThreadWorld(t)
	w.bob.syncing.Lock()
	defer w.bob.syncing.Unlock()
	if _, err := w.bob.SyncMailbox(context.Background(), SyncOptions{}); CodeOf(err) != CodeSyncInProgress {
		t.Fatalf("got %v", err)
	}
}

func TestSyncRejectsForeignProgress(t *testing.T) {
	w := newThreadWorld(t)
	shared := newMemoryProgress()
	_ = shared.SaveProgress(context.Background(), &MailboxProgress{Version: 1, Mailbox: bobBox, Store: aliceSt, Writers: map[syntax.DID]syntax.TID{}})
	w.bob.cfg.Progress = shared
	if _, err := w.bob.SyncMailbox(context.Background(), SyncOptions{}); CodeOf(err) != CodeInvalidMailboxCheckpoint {
		t.Fatalf("got %v", err)
	}
}

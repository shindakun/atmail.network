package atmail

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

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
// After 72 hours without a pass, a pass re-enumerates every writer, so an
// accepted sender's screened mail imports without a full pass.
func TestSyncWriterHistoryWindow(t *testing.T) {
	w := newThreadWorld(t)
	w.mailFrom(t, w.carol, bob, "screened")
	w.mailFrom(t, w.alice, bob, "also screened")
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	w.bob.cfg.Now = func() time.Time { return now }
	known := map[syntax.DID]bool{}
	w.bob.cfg.Admission = Admission{Known: func(_ context.Context, d syntax.DID) (bool, error) { return known[d], nil }}
	if r := syncOK(t, w.bob, SyncOptions{}); r.Screened != 2 {
		t.Fatalf("first pass %+v", r)
	}
	known[carol] = true
	now = now.Add(71 * time.Hour)
	if r := syncOK(t, w.bob, SyncOptions{}); r.Received != 0 {
		t.Fatalf("inside the window %+v", r)
	}
	now = now.Add(72 * time.Hour)
	if r := syncOK(t, w.bob, SyncOptions{}); r.Received != 1 || r.Screened != 1 {
		t.Fatalf("after the window %+v", r)
	}
	// A clock that moved backward also re-enumerates.
	known[alice] = true
	if r := syncOK(t, w.bob, SyncOptions{}); r.Received != 0 {
		t.Fatalf("same time %+v", r)
	}
	now = now.Add(-time.Hour)
	if r := syncOK(t, w.bob, SyncOptions{}); r.Received != 1 {
		t.Fatalf("clock moved back %+v", r)
	}
}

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
// jsonProgress keeps progress and mirrors as JSON, as SQLite stores them,
// so a restart sees only what survives encoding.
type jsonProgress struct {
	mu   sync.Mutex
	rows map[string][]byte
}

func (j *jsonProgress) load(key string, v any) (bool, error) {
	j.mu.Lock()
	raw, ok := j.rows[key]
	j.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, v)
}

func (j *jsonProgress) save(key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.rows == nil {
		j.rows = map[string][]byte{}
	}
	j.rows[key] = raw
	return nil
}

func (j *jsonProgress) LoadProgress(_ context.Context, mailbox syntax.SpaceRef) (*MailboxProgress, error) {
	var p MailboxProgress
	if ok, err := j.load("p "+string(mailbox), &p); !ok || err != nil {
		return nil, err
	}
	return &p, nil
}

func (j *jsonProgress) SaveProgress(_ context.Context, p *MailboxProgress) error {
	return j.save("p "+string(p.Mailbox), p)
}

func (j *jsonProgress) LoadMirror(_ context.Context, mailbox syntax.SpaceRef, writer syntax.DID) (*Mirror, error) {
	var m Mirror
	if ok, err := j.load("m "+string(mailbox)+" "+string(writer), &m); !ok || err != nil {
		return nil, err
	}
	return &m, nil
}

func (j *jsonProgress) SaveMirror(_ context.Context, mailbox syntax.SpaceRef, writer syntax.DID, m *Mirror) error {
	return j.save("m "+string(mailbox)+" "+string(writer), m)
}

type progressStore interface {
	MailboxProgressStore
	MirrorStore
}

func TestSyncResumesFromProgress(t *testing.T) {
	for name, store := range map[string]func() progressStore{
		"memory": func() progressStore { return newMemoryProgress() },
		"json":   func() progressStore { return &jsonProgress{} },
	} {
		t.Run(name, func(t *testing.T) {
			w := newThreadWorld(t)
			w.mailFrom(t, w.alice, bob, "a")
			shared := store()
			w.bob.cfg.Progress, w.bob.cfg.Mirrors = shared, shared
			syncOK(t, w.bob, SyncOptions{})
			restart := func() *Client {
				c, err := newClient(Config{Session: fakeSession{bob}, Mailbox: bobBox, Store: bobSt, Progress: shared, Mirrors: shared, Now: w.bob.cfg.Now}, w.bob.ad)
				if err != nil {
					t.Fatal(err)
				}
				return c
			}
			before := w.fetches(bobBox, alice)
			if r := syncOK(t, restart(), SyncOptions{}); r.Received != 0 || w.fetches(bobBox, alice) != before {
				t.Fatalf("restarted pass %+v", r)
			}
			p, _ := shared.LoadProgress(context.Background(), bobBox)
			if p.SpaceCursor == "" || p.Writers[alice] == "" {
				t.Fatalf("progress %+v", p)
			}
			// New mail after the restart imports from the saved progress.
			w.mailFrom(t, w.alice, bob, "b")
			if r := syncOK(t, restart(), SyncOptions{}); r.Received != 1 {
				t.Fatalf("pass after new mail %+v", r)
			}

			// Progress saved before a pass completes has no cursor. It must
			// load and let the next pass finish (the M3 e2e failure).
			partial := &MailboxProgress{Version: 1, Mailbox: bobBox, Store: bobSt, Writers: map[syntax.DID]syntax.TID{}}
			fresh := store()
			if err := fresh.SaveProgress(context.Background(), partial); err != nil {
				t.Fatal(err)
			}
			shared = fresh
			if r := syncOK(t, restart(), SyncOptions{}); r.Received+r.Duplicates == 0 {
				t.Fatalf("pass from partial progress %+v", r)
			}
		})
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

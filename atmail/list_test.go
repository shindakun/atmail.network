package atmail

import (
	"context"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

var carolSt = syntax.SpaceRef("at:space/did:example:carol/network.atmail.store/self")

// threadWorld is a memory network with three clients and a clock that
// advances one second per reading.
type threadWorld struct {
	n                 *network
	alice, bob, carol *Client
	cps               map[syntax.DID]*memCheckpoints
}

func newThreadWorld(t *testing.T) *threadWorld {
	t.Helper()
	n := newNetwork()
	aliceBox := syntax.SpaceRef("at:space/did:example:alice/network.atmail.mailbox/incoming")
	n.declarations[alice] = recipient(alice, aliceBox)
	n.declarations[bob] = recipient(bob, bobBox)
	n.declarations[carol] = recipient(carol, carolBox)
	clock := t0
	now := func() time.Time { clock = clock.Add(time.Second); return clock }
	w := &threadWorld{n: n, cps: map[syntax.DID]*memCheckpoints{}}
	mk := func(did syntax.DID, box, st syntax.SpaceRef) *Client {
		w.cps[did] = &memCheckpoints{}
		c, err := newClient(Config{Session: fakeSession{did}, Mailbox: box, Store: st, Checkpoints: w.cps[did], Now: now},
			&memAdapter{n: n, did: did, store: st, fail: map[string]bool{}})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	w.alice, w.bob, w.carol = mk(alice, aliceBox, aliceSt), mk(bob, bobBox, bobSt), mk(carol, carolBox, carolSt)
	return w
}

// deliver receives the last send of from at each recipient client.
func (w *threadWorld) deliver(t *testing.T, from syntax.DID, to map[syntax.DID]*Client) map[syntax.DID]*MailPair {
	t.Helper()
	cps := w.cps[from].saved
	cp := cps[len(cps)-1]
	out := map[syntax.DID]*MailPair{}
	for _, d := range cp.Prepared.Deliveries {
		c, ok := to[d.Recipient.DID]
		if !ok {
			continue
		}
		got, err := c.Receive(context.Background(), d.URI, ReceiveOptions{})
		if err != nil || got.Status != Received {
			t.Fatalf("receive at %s: %+v, %v", d.Recipient.DID, got, err)
		}
		out[d.Recipient.DID] = got.Pair
	}
	return out
}

func (w *threadWorld) send(t *testing.T, c *Client, in ComposeInput, opts SendOptions) *SentMessage {
	t.Helper()
	s, err := c.Send(context.Background(), in, opts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func subjects(p *MailPage) []string {
	var out []string
	for _, it := range p.Items {
		out = append(out, str(obj(obj(it.Mail.Value["envelope"])["contents"])["subject"]))
	}
	return out
}

func TestListMail(t *testing.T) {
	w := newThreadWorld(t)
	ctx := context.Background()
	for _, s := range []string{"one", "two", "three"} {
		w.send(t, w.alice, ComposeInput{To: []string{bob.String()}, Subject: s, Text: s}, SendOptions{})
		w.deliver(t, alice, map[syntax.DID]*Client{bob: w.bob})
	}
	inbox, err := w.bob.ListMail(ctx, ListMailOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := subjects(inbox); len(got) != 3 || got[0] != "three" || got[2] != "one" || inbox.Cursor != "" {
		t.Fatalf("inbox %v, cursor %q", got, inbox.Cursor)
	}
	outbox, err := w.alice.ListMail(ctx, ListMailOptions{View: ViewOutbox})
	if err != nil || len(outbox.Items) != 3 {
		t.Fatalf("outbox %v, %v", subjects(outbox), err)
	}
	if empty, err := w.alice.ListMail(ctx, ListMailOptions{}); err != nil || len(empty.Items) != 0 {
		t.Fatalf("alice inbox %v, %v", empty, err)
	}

	// Pages of one, with cursors.
	var seen []string
	opts := ListMailOptions{Limit: 1}
	for range 5 {
		p, err := w.bob.ListMail(ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, subjects(p)...)
		if p.Cursor == "" {
			break
		}
		opts.Cursor = p.Cursor
	}
	if len(seen) != 3 || seen[0] != "three" || seen[1] != "two" || seen[2] != "one" {
		t.Fatalf("pages %v", seen)
	}

	first, _ := w.bob.ListMail(ctx, ListMailOptions{Limit: 1})
	for name, tt := range map[string]struct {
		opts ListMailOptions
		code Code
	}{
		"view":            {ListMailOptions{View: "spam"}, CodeInvalidMailView},
		"limit":           {ListMailOptions{Limit: 101}, CodeInvalidMailLimit},
		"negative limit":  {ListMailOptions{Limit: -1}, CodeInvalidMailLimit},
		"label":           {ListMailOptions{Labels: []string{"work"}}, CodeInvalidMailLabels},
		"garbage cursor":  {ListMailOptions{Cursor: "!!"}, CodeInvalidMailCursor},
		"cursor of inbox": {ListMailOptions{View: ViewAll, Cursor: first.Cursor}, CodeInvalidMailCursor},
	} {
		if _, err := w.bob.ListMail(ctx, tt.opts); CodeOf(err) != tt.code {
			t.Errorf("%s: got %v, want %s", name, err, tt.code)
		}
	}
	if p, err := w.bob.ListMail(ctx, ListMailOptions{View: ViewAll, Labels: []string{"archive"}}); err != nil || len(p.Items) != 0 {
		t.Fatalf("archive label %v, %v", p, err)
	}
}

func TestGetMail(t *testing.T) {
	w := newThreadWorld(t)
	sent := w.send(t, w.alice, ComposeInput{To: []string{bob.String()}, Subject: "hi"}, SendOptions{})
	w.deliver(t, alice, map[syntax.DID]*Client{bob: w.bob})
	got, err := w.bob.GetMail(context.Background(), sent.RecordKey)
	if err != nil || got == nil || got.Mail.RecordKey != sent.RecordKey {
		t.Fatalf("got %+v, %v", got, err)
	}
	if none, err := w.bob.GetMail(context.Background(), "00"); err != nil || none != nil {
		t.Fatalf("absent: %+v, %v", none, err)
	}
}

func lookupFor(c *Client) func(string) (map[string]any, error) {
	return func(key string) (map[string]any, error) {
		p, err := c.GetMail(context.Background(), key)
		if err != nil || p == nil {
			return nil, err
		}
		return p.Mail.Value, nil
	}
}

// The demo's reply case: history resolves from the account's own copies.
func TestReplyHistory(t *testing.T) {
	w := newThreadWorld(t)
	ctx := context.Background()
	orig := w.send(t, w.alice, ComposeInput{To: []string{bob.String()}, Subject: "Plans", Text: "first"}, SendOptions{})
	w.deliver(t, alice, map[syntax.DID]*Client{bob: w.bob})

	if _, err := w.bob.Reply(ctx, "missing", ComposeInput{To: []string{alice.String()}}, SendOptions{}); CodeOf(err) != CodeMailNotFound {
		t.Fatalf("reply to missing: %v", err)
	}
	reply, err := w.bob.Reply(ctx, orig.RecordKey, ComposeInput{To: []string{alice.String()}, Text: "second"}, SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := w.deliver(t, bob, map[syntax.DID]*Client{alice: w.alice})[alice]
	contents := obj(obj(got.Mail["envelope"])["contents"])
	if contents["subject"] != "Re: Plans" || len(arr(contents["ancestors"])) != 1 {
		t.Fatalf("reply contents %v", contents)
	}
	// Alice resolves the parent from her own sent copy.
	h, err := ResolveHistory(got.Mail, lookupFor(w.alice))
	if err != nil || len(h) != 1 || h[0].Source != HistoryStored || str(obj(h[0].Envelope["contents"])["subject"]) != "Plans" {
		t.Fatalf("alice history %+v, %v", h, err)
	}
	// Bob's outgoing reply resolves its parent from his inbox.
	bobCopy, _ := w.bob.GetMail(ctx, reply.RecordKey)
	h, err = ResolveHistory(bobCopy.Mail.Value, lookupFor(w.bob))
	if err != nil || len(h) != 1 || h[0].Source != HistoryStored {
		t.Fatalf("bob history %+v, %v", h, err)
	}
	// A reply to a reply keeps "Re:" once.
	if _, err := w.alice.Reply(ctx, got.RecordKey, ComposeInput{To: []string{bob.String()}}, SendOptions{}); err != nil {
		t.Fatal(err)
	}
	again := w.deliver(t, alice, map[syntax.DID]*Client{bob: w.bob})[bob]
	if s := obj(obj(again.Mail["envelope"])["contents"])["subject"]; s != "Re: Plans" {
		t.Fatalf("subject %v", s)
	}
}

// The demo's context case: adding Carol to a reply forwards the parent to her,
// and not to Alice, who sent it.
func TestReplyContext(t *testing.T) {
	w := newThreadWorld(t)
	ctx := context.Background()
	orig := w.send(t, w.alice, ComposeInput{To: []string{bob.String()}, Subject: "Plans", Text: "first",
		Attachments: []AttachmentInput{{Name: "a.txt", MimeType: "text/plain", Bytes: []byte("context bytes")}}}, SendOptions{})
	w.deliver(t, alice, map[syntax.DID]*Client{bob: w.bob})

	// The demo's policy: context only for recipients who were not party to
	// the ancestor.
	policy := func(r Recipient, env map[string]any) bool {
		c := obj(env["contents"])
		if str(c["sender"]) == r.DID.String() {
			return false
		}
		for _, x := range append(arr(c["to"]), arr(c["cc"])...) {
			if str(x) == r.DID.String() {
				return false
			}
		}
		return true
	}
	if _, err := w.bob.Reply(ctx, orig.RecordKey, ComposeInput{To: []string{alice.String(), carol.String()}, Text: "adding Carol"}, SendOptions{Context: policy}); err != nil {
		t.Fatal(err)
	}
	cp := w.cps[bob].saved[len(w.cps[bob].saved)-1]
	for _, d := range cp.Prepared.Deliveries {
		n := len(arr(d.Value["context"]))
		if (d.Recipient.DID == carol) != (n == 1) {
			t.Fatalf("%s has %d context entries", d.Recipient.DID, n)
		}
	}
	got := w.deliver(t, bob, map[syntax.DID]*Client{alice: w.alice, carol: w.carol})
	h, err := ResolveHistory(got[carol].Mail, lookupFor(w.carol))
	if err != nil || len(h) != 1 || h[0].Source != HistoryContext || h[0].SharedBy != bob {
		t.Fatalf("carol history %+v, %v", h, err)
	}
	h, err = ResolveHistory(got[alice].Mail, lookupFor(w.alice))
	if err != nil || len(h) != 1 || h[0].Source != HistoryStored {
		t.Fatalf("alice history %+v, %v", h, err)
	}
	// Carol has the context, not the ancestor as mail.
	if p, _ := w.carol.GetMail(ctx, orig.RecordKey); p != nil {
		t.Fatal("context imported as mail")
	}
	// OmitContext sends none.
	if _, err := w.bob.Reply(ctx, orig.RecordKey, ComposeInput{To: []string{carol.String()}}, SendOptions{OmitContext: true}); err != nil {
		t.Fatal(err)
	}
	last := w.cps[bob].saved[len(w.cps[bob].saved)-1]
	if len(arr(last.Prepared.Deliveries[0].Value["context"])) != 0 {
		t.Fatal("OmitContext sent context")
	}
}

func TestHistoryMissingAndMismatch(t *testing.T) {
	w := newThreadWorld(t)
	ctx := context.Background()
	orig := w.send(t, w.alice, ComposeInput{To: []string{bob.String()}, Subject: "x"}, SendOptions{})
	w.deliver(t, alice, map[syntax.DID]*Client{bob: w.bob})
	if _, err := w.bob.Reply(ctx, orig.RecordKey, ComposeInput{To: []string{carol.String()}}, SendOptions{OmitContext: true}); err != nil {
		t.Fatal(err)
	}
	got := w.deliver(t, bob, map[syntax.DID]*Client{carol: w.carol})[carol]
	h, err := ResolveHistory(got.Mail, lookupFor(w.carol))
	if err != nil || len(h) != 1 || h[0].Source != HistoryMissing {
		t.Fatalf("missing: %+v, %v", h, err)
	}
	// A retained copy with another envelope CID is not the ancestor.
	wrong := func(string) (map[string]any, error) {
		p, _ := w.bob.GetMail(ctx, orig.RecordKey)
		m, _ := clone(p.Mail.Value)
		m["envelopeCid"] = p.Mail.Value["envelopeCid"]
		obj(obj(m["envelope"])["contents"])["subject"] = "tampered"
		c, _ := cidOf(obj(m["envelope"]))
		l, _ := link(c)
		m["envelopeCid"] = l
		return m, nil
	}
	h, err = ResolveHistory(got.Mail, wrong)
	if err != nil || h[0].Source != HistoryMissing {
		t.Fatalf("mismatch: %+v, %v", h, err)
	}
}

func TestReplyAncestorsBound(t *testing.T) {
	var refs []any
	for i := range 32 {
		refs = append(refs, map[string]any{"sender": "did:example:a", "messageId": newUUID(), "envelopeCid": nil, "n": i})
	}
	env := map[string]any{"contents": map[string]any{"sender": "did:example:b", "messageId": "m", "ancestors": refs}}
	got := replyAncestors(env, "bafy")
	if len(got) != 32 || got[0].MessageID != str(obj(refs[0])["messageId"]) || got[31].MessageID != "m" || got[1].MessageID != str(obj(refs[2])["messageId"]) {
		t.Fatalf("got %d refs", len(got))
	}
}

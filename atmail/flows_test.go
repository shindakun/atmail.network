package atmail

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/validate"
	"github.com/shindakun/atmail.network/internal/conformance"
)

const (
	alice    = syntax.DID("did:example:alice")
	bob      = syntax.DID("did:example:bob")
	carol    = syntax.DID("did:example:carol")
	bobBox   = syntax.SpaceRef("at:space/did:example:bob/network.atmail.mailbox/incoming")
	carolBox = syntax.SpaceRef("at:space/did:example:carol/network.atmail.mailbox/incoming")
	aliceSt  = syntax.SpaceRef("at:space/did:example:alice/network.atmail.store/self")
	bobSt    = syntax.SpaceRef("at:space/did:example:bob/network.atmail.store/self")
)

var t0 = time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC)

func fixture(t *testing.T, name string) map[string]any {
	t.Helper()
	b, err := conformance.Read("records/" + name)
	if err != nil {
		t.Fatal(err)
	}
	v, err := fromJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func mustCID(t *testing.T, v map[string]any) syntax.CID {
	t.Helper()
	c, err := cidOf(v)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func wantCode(t *testing.T, err error, code Code) {
	t.Helper()
	if got := CodeOf(err); got != code {
		t.Fatalf("code %q (%v), want %q", got, err, code)
	}
}

// Importing the conformance delivery gives the conformance mail and state,
// which the TypeScript SDK produced.
func TestInspectMatchesFixtures(t *testing.T) {
	delivery := fixture(t, "delivery.json")
	uri := string(bobBox) + "/did:example:alice/network.atmail.delivery/one"
	pair, err := inspectDelivery(&AuthenticatedDelivery{URI: uri, CID: mustCID(t, delivery), Value: delivery}, importOptions{
		owner: bob, mailbox: bobBox, receivedAt: t0, labels: []string{"29ab6b9d-d003-42ee-a788-6fe93c4f79af"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if mustCID(t, pair.Mail) != mustCID(t, fixture(t, "mail.json")) {
		t.Errorf("mail differs from mail.json")
	}
	if mustCID(t, pair.State) != mustCID(t, fixture(t, "state.json")) {
		t.Errorf("state differs from state.json")
	}
	if pair.RecordKey != "210f69f28ca35e610f700e1d131a07d66596a3edb34b19ce93f69e4310433be1" {
		t.Errorf("record key %s", pair.RecordKey)
	}
}

func TestInspectRejects(t *testing.T) {
	delivery := fixture(t, "delivery.json")
	good := string(bobBox) + "/did:example:alice/network.atmail.delivery/one"
	opts := importOptions{owner: bob, mailbox: bobBox, receivedAt: t0}
	tests := map[string]struct {
		uri  string
		cid  syntax.CID
		opts importOptions
		code Code
	}{
		"other mailbox":  {strings.Replace(good, "incoming", "other", 1), mustCID(t, delivery), opts, CodeMailboxAuthorityMismatch},
		"not a delivery": {strings.Replace(good, "network.atmail.delivery", "network.atmail.mail", 1), mustCID(t, delivery), opts, CodeInvalidDeliveryURI},
		"no record key":  {string(bobBox), mustCID(t, delivery), opts, CodeInvalidDeliveryURI},
		"wrong cid":      {good, mustCID(t, fixture(t, "mail.json")), opts, CodeDeliveryCidMismatch},
		"mailbox owner":  {good, mustCID(t, delivery), importOptions{owner: carol, mailbox: bobBox, receivedAt: t0}, CodeMailboxAuthorityMismatch},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := inspectDelivery(&AuthenticatedDelivery{URI: tt.uri, CID: tt.cid, Value: delivery}, tt.opts)
			wantCode(t, err, tt.code)
		})
	}
	// The writer in the URI must be the envelope sender.
	other := string(bobBox) + "/did:example:carol/network.atmail.delivery/one"
	if _, err := inspectDelivery(&AuthenticatedDelivery{URI: other, CID: mustCID(t, delivery), Value: delivery}, opts); err == nil {
		t.Fatal("accepted a delivery written by another DID")
	}
}

func recipient(did syntax.DID, box syntax.SpaceRef) Recipient {
	return Recipient{DID: did, Mailbox: box, Version: 1}
}

func compose(t *testing.T, input ComposeInput) (*draft, *FinalizedMessage) {
	t.Helper()
	d, err := createDraft(input, newUUID(), t0)
	if err != nil {
		t.Fatal(err)
	}
	m, err := finalizeDraft(d, alice, "e44c7a2c-6395-4556-bbc6-a93ceb6eb35d", t0)
	if err != nil {
		t.Fatal(err)
	}
	return d, m
}

func TestComposeRecipients(t *testing.T) {
	d, m := compose(t, ComposeInput{
		To:  []string{"did:example:bob", "did:example:bob"},
		Cc:  []string{"did:example:bob", "did:example:carol"},
		Bcc: []string{"did:example:carol", "did:example:dave"},
	})
	if got := arr(obj(d.value["contents"])["cc"]); len(got) != 1 || got[0] != "did:example:carol" {
		t.Fatalf("cc %v", got)
	}
	if got := arr(d.value["bcc"]); len(got) != 1 || got[0] != "did:example:dave" {
		t.Fatalf("bcc %v", got)
	}
	want := []SentRecipient{{bob, RoleTo}, {carol, RoleCc}, {"did:example:dave", RoleBcc}}
	if len(m.Recipients) != len(want) {
		t.Fatalf("recipients %v", m.Recipients)
	}
	for i := range want {
		if m.Recipients[i] != want[i] {
			t.Fatalf("recipients %v", m.Recipients)
		}
	}
	key, _ := mailKey(alice, "e44c7a2c-6395-4556-bbc6-a93ceb6eb35d")
	if m.RecordKey != key || m.EnvelopeCID != mustCID(t, m.Envelope) {
		t.Fatal("record key or envelope CID")
	}
}

func TestComposeLimits(t *testing.T) {
	many := make([]AttachmentInput, validate.Ceilings.MaxAttachments+1)
	for i := range many {
		many[i] = AttachmentInput{Name: "f", MimeType: "text/plain", Bytes: []byte{1}}
	}
	_, err := createDraft(ComposeInput{To: []string{"did:example:bob"}, Attachments: many}, newUUID(), t0)
	wantCode(t, err, CodeTooManyAttachments)
	big := []AttachmentInput{{Name: "f", MimeType: "x/y", Bytes: make([]byte, validate.Ceilings.MaxAttachmentBytes+1)}}
	_, err = createDraft(ComposeInput{To: []string{"did:example:bob"}, Attachments: big}, newUUID(), t0)
	wantCode(t, err, CodeAttachmentTooLarge)

	d, err := createDraft(ComposeInput{}, newUUID(), t0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = finalizeDraft(d, alice, newUUID(), t0)
	wantCode(t, err, CodeInvalidRecipientCount)
	var to []string
	for i := range 101 {
		to = append(to, "did:example:r"+strings.Repeat("x", i+1))
	}
	if d, err = createDraft(ComposeInput{To: to}, newUUID(), t0); err == nil {
		_, err = finalizeDraft(d, alice, newUUID(), t0)
	}
	if err == nil {
		t.Fatal("accepted 101 recipients")
	}
}

func prepared(t *testing.T) *PreparedSend {
	t.Helper()
	_, m := compose(t, ComposeInput{
		To:          []string{"did:example:bob"},
		Bcc:         []string{"did:example:carol"},
		Subject:     "Meeting notes",
		Text:        "Here are the **notes**.",
		Attachments: []AttachmentInput{{Name: "notes.txt", MimeType: "text/plain", Bytes: []byte("Discuss the prototype")}},
	})
	p, err := prepareSend(m, []Recipient{recipient(carol, carolBox), recipient(bob, bobBox)}, t0, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPrepareAndSentCopy(t *testing.T) {
	p := prepared(t)
	if len(p.Deliveries) != 2 {
		t.Fatalf("%d deliveries", len(p.Deliveries))
	}
	for _, d := range p.Deliveries {
		if d.URI != deliveryURI(d.Recipient.Mailbox, alice, d.RecordKey) || d.CID != mustCID(t, d.Value) {
			t.Fatalf("delivery %s", d.URI)
		}
	}
	if err := validatePreparedSend(p); err != nil {
		t.Fatal(err)
	}
	pubs := []Publication{
		{URI: p.Deliveries[0].URI, CID: p.Deliveries[0].CID, ConfirmedAt: "2026-11-28T18:00:02.000Z"},
		{URI: p.Deliveries[1].URI, CID: p.Deliveries[1].CID, ConfirmedAt: "2026-11-28T18:00:01.500Z"},
	}
	_, err := createSentCopy(p, pubs[:1], isoTime(t0))
	wantCode(t, err, CodeIncompletePublication)
	sent, err := createSentCopy(p, pubs, isoTime(t0))
	if err != nil {
		t.Fatal(err)
	}
	if sent.State["sentAt"] != "2026-11-28T18:00:01.500Z" || sent.RecordKey != p.RecordKey {
		t.Fatalf("copy state %v", sent.State)
	}
	if rs := arr(sent.Mail["recipients"]); len(rs) != 2 || obj(rs[1])["role"] != "bcc" {
		t.Fatalf("copy recipients %v", rs)
	}

	// Bob imports his delivery: same mail key, same envelope.
	d := p.Deliveries[1]
	pair, err := inspectDelivery(&AuthenticatedDelivery{URI: d.URI, CID: d.CID, Value: d.Value}, importOptions{owner: bob, mailbox: bobBox, receivedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if pair.RecordKey != p.RecordKey || mustCID(t, obj(pair.Mail["envelope"])) != p.EnvelopeCID {
		t.Fatal("import does not match the send")
	}
	// The envelope Bob receives carries no Bcc.
	for _, x := range arr(obj(obj(pair.Mail["envelope"])["contents"])["to"]) {
		if x == carol.String() {
			t.Fatal("Bcc recipient visible to Bob")
		}
	}
}

func TestPrepareRejects(t *testing.T) {
	_, m := compose(t, ComposeInput{To: []string{"did:example:bob"}})
	tests := map[string]struct {
		targets []Recipient
		code    Code
	}{
		"missing target": {nil, CodeRecipientSetMismatch},
		"extra target":   {[]Recipient{recipient(bob, bobBox), recipient(carol, carolBox)}, CodeRecipientSetMismatch},
		"other mailbox":  {[]Recipient{recipient(bob, carolBox)}, CodeMailboxAuthorityMismatch},
		"version 2":      {[]Recipient{{DID: bob, Mailbox: bobBox, Version: 2}}, CodeUnsupportedVersion},
		"not a mailbox":  {[]Recipient{recipient(bob, "at:space/did:example:bob/network.atmail.store/self")}, CodeInvalidMailboxType},
		"tiny limit":     {[]Recipient{{DID: bob, Mailbox: bobBox, Version: 1, Limits: map[string]any{"maxDeliveryBytes": int64(10)}}}, Code(validate.DeliveryTooLarge)},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := prepareSend(m, tt.targets, t0, nil)
			wantCode(t, err, tt.code)
		})
	}
	bad := *m
	bad.RecordKey = strings.Repeat("0", 64)
	_, err := prepareSend(&bad, []Recipient{recipient(bob, bobBox)}, t0, nil)
	wantCode(t, err, CodeMailKeyMismatch)
	bad = *m
	bad.EnvelopeCID = mustCID(t, map[string]any{"x": "y"})
	_, err = prepareSend(&bad, []Recipient{recipient(bob, bobBox)}, t0, nil)
	wantCode(t, err, CodeEnvelopeCidMismatch)
}

func TestPlanRetention(t *testing.T) {
	delivery := fixture(t, "delivery.json")
	uri := string(bobBox) + "/did:example:alice/network.atmail.delivery/one"
	pair, err := inspectDelivery(&AuthenticatedDelivery{URI: uri, CID: mustCID(t, delivery), Value: delivery}, importOptions{owner: bob, mailbox: bobBox, receivedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	store := Store{OwnerDID: bob, Space: bobSt}

	r, err := planRetention(store, pair, MailSnapshot{Kind: MailAbsent}, copyNeverAttempted)
	if err != nil || r.suppressed || len(r.plan.writes) != 2 || len(r.plan.checks) != 2 || len(r.plan.requiredBlobs) != 1 ||
		r.plan.suppression.sender != alice || r.plan.suppression.recipient != bob {
		t.Fatalf("absent: %+v, %v", r, err)
	}
	if r, err := planRetention(store, pair, MailSnapshot{Kind: MailDeleted}, copyNeverAttempted); err != nil || !r.suppressed {
		t.Fatalf("deleted: %+v, %v", r, err)
	}
	present := MailSnapshot{Kind: MailPresent, Pair: &PairSnapshot{
		Mail:  Snapshot{RecordKey: pair.RecordKey, CID: mustCID(t, pair.Mail), Value: pair.Mail},
		State: Snapshot{RecordKey: pair.RecordKey, CID: mustCID(t, pair.State), Value: pair.State},
	}}
	if r, err := planRetention(store, pair, present, copyNeverAttempted); err != nil || len(r.plan.writes) != 0 || len(r.plan.checks) != 2 {
		t.Fatalf("duplicate: %+v, %v", r, err)
	}
	_, err = planRetention(Store{OwnerDID: alice, Space: bobSt}, pair, MailSnapshot{}, copyNeverAttempted)
	wantCode(t, err, CodeInvalidStore)

	// A sent copy after an uncertain save is never recreated.
	p := prepared(t)
	var pubs []Publication
	for _, d := range p.Deliveries {
		pubs = append(pubs, Publication{URI: d.URI, CID: d.CID, ConfirmedAt: isoTime(t0)})
	}
	sent, err := createSentCopy(p, pubs, isoTime(t0))
	if err != nil {
		t.Fatal(err)
	}
	aliceStore := Store{OwnerDID: alice, Space: aliceSt}
	_, err = planRetention(aliceStore, sent, MailSnapshot{Kind: MailAbsent}, copyUncertain)
	wantCode(t, err, CodeUncertainCopySave)
	if _, err := planRetention(aliceStore, sent, MailSnapshot{Kind: MailAbsent}, copyNeverAttempted); err != nil {
		t.Fatal(err)
	}
}

func TestCompareTimestamps(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"2026-11-28T18:00:00.000Z", "2026-11-28T18:00:01.000Z", -1},
		{"2026-11-28T18:00:00.5Z", "2026-11-28T18:00:00.499Z", 1},
		{"2026-11-28T18:00:00.10Z", "2026-11-28T18:00:00.1Z", -1}, // Equal fractions fall back to string order, as in JS.
		{"2026-11-28T18:00:00.000Z", "2026-11-28T18:00:00.000Z", 0},
	}
	for _, tt := range tests {
		if got := compareTimestamps(tt.a, tt.b); got != tt.want {
			t.Errorf("compare(%s, %s) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestErrors(t *testing.T) {
	e := &Error{Code: CodeWriteConflict, Message: "m", Err: errors.New("x")}
	if !strings.Contains(e.Error(), "WriteConflict") || !errors.Is(e, e.Err) || CodeOf(e) != CodeWriteConflict {
		t.Fatal(e)
	}
	if CodeOf(errors.New("plain")) != "" {
		t.Fatal("code of a plain error")
	}
}

package atmail

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/validate"
)

// Recipient is a discovered recipient.
type Recipient struct {
	DID     syntax.DID
	Mailbox syntax.SpaceRef
	Version int64
	// Limits are the advertised limits, as the declaration states them.
	Limits map[string]any
}

// PreparedDelivery is one delivery ready to publish.
type PreparedDelivery struct {
	Recipient Recipient
	RecordKey string
	URI       string
	CID       syntax.CID
	Value     map[string]any
}

// PreparedSend is a finalized message and its deliveries. It is local
// recovery data, never a record.
type PreparedSend struct {
	FinalizedMessage
	Deliveries []PreparedDelivery
}

// Publication is the sender host's confirmation of one delivery.
type Publication struct {
	URI         string
	CID         syntax.CID
	ConfirmedAt string
}

// MailPair is a mail record and its state, under one mail key.
type MailPair struct {
	RecordKey string
	Mail      map[string]any
	State     map[string]any
}

// requireMailbox requires a mailbox space reference, owned by did when set.
func requireMailbox(ref syntax.SpaceRef, did syntax.DID) error {
	r, err := syntax.ParseSpaceRef(ref.String())
	if err != nil || r.SpaceType().String() != typeMailbox {
		return &Error{Code: CodeInvalidMailboxType}
	}
	if did != "" && r.SpaceAuthority() != did {
		return &Error{Code: CodeMailboxAuthorityMismatch}
	}
	return nil
}

func deliveryURI(mailbox syntax.SpaceRef, sender syntax.DID, rkey string) string {
	return fmt.Sprintf("%s/%s/%s/%s", mailbox, sender, collDelivery, rkey)
}

func (m *FinalizedMessage) sender() syntax.DID {
	return syntax.DID(str(obj(m.Envelope["contents"])["sender"]))
}

// sentMail is the sender's mail record before publication, for validation.
func (m *FinalizedMessage) sentMail(storedAt string, context []any) (map[string]any, error) {
	l, err := link(m.EnvelopeCID)
	if err != nil {
		return nil, err
	}
	mail := map[string]any{
		"$type":       collMail,
		"envelope":    m.Envelope,
		"envelopeCid": l,
		"storedAt":    storedAt,
		"recipients":  recipientsValue(m.Recipients),
	}
	if len(context) > 0 {
		mail["context"] = context
	}
	return mail, nil
}

// prepareSend builds one delivery per target, as send.ts prepareSend does.
// Each delivery gets a random UUID record key, and the context the map holds
// for its recipient.
func prepareSend(m *FinalizedMessage, targets []Recipient, now time.Time, contexts map[syntax.DID][]any) (*PreparedSend, error) {
	envCID, err := cidOf(m.Envelope)
	if err != nil {
		return nil, err
	}
	if err := rule(envCID == m.EnvelopeCID, CodeEnvelopeCidMismatch); err != nil {
		return nil, err
	}
	contents := obj(m.Envelope["contents"])
	sender := m.sender()
	if err := checkMailKey(m.RecordKey, sender, str(contents["messageId"])); err != nil {
		return nil, err
	}
	ts := isoTime(now)
	mail, err := m.sentMail(ts, nil)
	if err != nil {
		return nil, err
	}
	if err := check(mail, validate.Context{RecordKey: m.RecordKey, OwnerDID: sender.String()}); err != nil {
		return nil, err
	}
	seen := map[syntax.DID]bool{}
	for _, t := range targets {
		seen[t.DID] = true
	}
	ok := len(targets) == len(m.Recipients) && len(seen) == len(targets)
	for _, r := range m.Recipients {
		ok = ok && seen[r.DID]
	}
	if err := rule(ok, CodeRecipientSetMismatch); err != nil {
		return nil, err
	}

	envLink, err := link(m.EnvelopeCID)
	if err != nil {
		return nil, err
	}
	p := &PreparedSend{FinalizedMessage: *m}
	for _, r := range targets {
		if err := requireMailbox(r.Mailbox, r.DID); err != nil {
			return nil, err
		}
		if err := rule(r.Version == 1, CodeUnsupportedVersion); err != nil {
			return nil, err
		}
		key := newUUID()
		uri := deliveryURI(r.Mailbox, sender, key)
		if _, err := syntax.ParseSpaceURI(uri); err != nil {
			return nil, &Error{Code: CodeInvalidDeliveryURI, Err: err}
		}
		env, err := clone(m.Envelope)
		if err != nil {
			return nil, err
		}
		value := map[string]any{
			"$type":       collDelivery,
			"version":     int64(1),
			"envelope":    env,
			"envelopeCid": envLink,
			"createdAt":   ts,
		}
		if ctx := contexts[r.DID]; len(ctx) > 0 {
			copied := make([]any, len(ctx))
			for i, e := range ctx {
				c, err := clone(obj(e))
				if err != nil {
					return nil, err
				}
				copied[i] = c
			}
			value["context"] = copied
		}
		if err := check(value, validate.Context{RecordKey: key, AuthorDID: sender.String(), Space: r.Mailbox.String(), Limits: r.Limits}); err != nil {
			return nil, err
		}
		c, err := cidOf(value)
		if err != nil {
			return nil, err
		}
		p.Deliveries = append(p.Deliveries, PreparedDelivery{Recipient: r, RecordKey: key, URI: uri, CID: c, Value: value})
	}
	mail, err = m.sentMail(ts, sentContext(p))
	if err != nil {
		return nil, err
	}
	if err := check(mail, validate.Context{RecordKey: m.RecordKey, OwnerDID: sender.String()}); err != nil {
		return nil, err
	}
	return p, nil
}

func checkMailKey(key string, sender syntax.DID, messageID string) error {
	want, err := mailKey(sender, messageID)
	if err != nil {
		return err
	}
	return rule(key == want, CodeMailKeyMismatch)
}

// sentContext is the union of delivered context in ancestry order, for the
// sender's copy.
func sentContext(p *PreparedSend) []any {
	var supplied []map[string]any
	for _, d := range p.Deliveries {
		for _, e := range arr(d.Value["context"]) {
			supplied = append(supplied, obj(e))
		}
	}
	var out []any
	for _, a := range arr(obj(p.Envelope["contents"])["ancestors"]) {
		ref := obj(a)
		for _, e := range supplied {
			c := obj(e["contents"])
			if c["sender"] == ref["sender"] && c["messageId"] == ref["messageId"] {
				out = append(out, e)
				break
			}
		}
	}
	return out
}

// validatePreparedSend checks persisted send material before any
// publication.
func validatePreparedSend(p *PreparedSend) error {
	sender := p.sender()
	mail, err := p.sentMail(str(obj(p.Envelope["contents"])["createdAt"]), sentContext(p))
	if err != nil {
		return err
	}
	if err := check(mail, validate.Context{RecordKey: p.RecordKey, OwnerDID: sender.String()}); err != nil {
		return err
	}
	if err := rule(len(p.Deliveries) == len(p.Recipients) && len(p.Deliveries) > 0, CodeIncompletePublication); err != nil {
		return err
	}
	dids := map[syntax.DID]bool{}
	for _, d := range p.Deliveries {
		dids[d.Recipient.DID] = true
	}
	ok := len(dids) == len(p.Deliveries)
	for _, r := range p.Recipients {
		ok = ok && dids[r.DID]
	}
	if err := rule(ok, CodeRecipientSetMismatch); err != nil {
		return err
	}
	for _, d := range p.Deliveries {
		if err := requireMailbox(d.Recipient.Mailbox, d.Recipient.DID); err != nil {
			return err
		}
		if err := rule(d.Recipient.Version == 1, CodeUnsupportedVersion); err != nil {
			return err
		}
		if err := rule(d.URI == deliveryURI(d.Recipient.Mailbox, sender, d.RecordKey), CodeInvalidDeliveryURI); err != nil {
			return err
		}
		if err := check(d.Value, validate.Context{RecordKey: d.RecordKey, AuthorDID: sender.String(), Space: d.Recipient.Mailbox.String(), Limits: d.Recipient.Limits}); err != nil {
			return err
		}
		c, err := cidOf(d.Value)
		if err != nil {
			return err
		}
		if err := rule(c == d.CID && linkString(d.Value["envelopeCid"]) == p.EnvelopeCID.String(), CodeDeliveryCidMismatch); err != nil {
			return err
		}
	}
	return nil
}

// sentState is the sender's state at sentAt.
func sentState(sentAt string) map[string]any {
	return map[string]any{"$type": collState, "read": true, "placement": "outbox", "labels": []any{}, "sentAt": sentAt}
}

// validatePublications checks confirmations against the prepared send.
func validatePublications(p *PreparedSend, pubs []Publication) error {
	uris := map[string]bool{}
	for _, pub := range pubs {
		uris[pub.URI] = true
	}
	if err := rule(len(uris) == len(pubs), CodeIncompletePublication); err != nil {
		return err
	}
	for _, pub := range pubs {
		i := slices.IndexFunc(p.Deliveries, func(d PreparedDelivery) bool { return d.URI == pub.URI })
		if err := rule(i >= 0 && p.Deliveries[i].CID == pub.CID, CodeIncompletePublication); err != nil {
			return err
		}
		if err := check(sentState(pub.ConfirmedAt), validate.Context{RecordKey: p.RecordKey}); err != nil {
			return err
		}
	}
	return nil
}

// createSentCopy builds the sender's retained copy once every publication is
// confirmed. sentAt is the earliest confirmation.
func createSentCopy(p *PreparedSend, pubs []Publication, storedAt string) (*MailPair, error) {
	if err := validatePreparedSend(p); err != nil {
		return nil, err
	}
	if err := rule(len(pubs) == len(p.Deliveries), CodeIncompletePublication); err != nil {
		return nil, err
	}
	if err := validatePublications(p, pubs); err != nil {
		return nil, err
	}
	times := make([]string, len(pubs))
	for i, pub := range pubs {
		times[i] = pub.ConfirmedAt
	}
	sort.Slice(times, func(i, j int) bool { return compareTimestamps(times[i], times[j]) < 0 })
	mail, err := p.sentMail(storedAt, sentContext(p))
	if err != nil {
		return nil, err
	}
	pair := &MailPair{RecordKey: p.RecordKey, Mail: mail, State: sentState(times[0])}
	if err := validatePair(pair, p.sender()); err != nil {
		return nil, err
	}
	return pair, nil
}

// validatePair checks a mail pair for owner.
func validatePair(pair *MailPair, owner syntax.DID) error {
	if pair.Mail["$type"] != collMail || pair.State["$type"] != collState {
		return &Error{Code: "UnexpectedType"}
	}
	if err := check(pair.Mail, validate.Context{RecordKey: pair.RecordKey, OwnerDID: owner.String()}); err != nil {
		return err
	}
	return check(pair.State, validate.Context{RecordKey: pair.RecordKey, OwnerDID: owner.String(), Envelope: obj(pair.Mail["envelope"])})
}

// compareInstants orders ISO times by whole second, then by the zero-padded
// fraction, as the SDK's datetime.ts compareInstants does.
func compareInstants(a, b string) int {
	ta, errA := time.Parse(time.RFC3339Nano, a)
	tb, errB := time.Parse(time.RFC3339Nano, b)
	if errA == nil && errB == nil {
		if d := ta.Unix() - tb.Unix(); d != 0 {
			if d < 0 {
				return -1
			}
			return 1
		}
	}
	fa, fb := fraction(a), fraction(b)
	for len(fa) < len(fb) {
		fa += "0"
	}
	for len(fb) < len(fa) {
		fb += "0"
	}
	return strings.Compare(fa, fb)
}

// compareTimestamps is compareInstants with a final string comparison, as
// send.ts compareTimestamps does.
func compareTimestamps(a, b string) int {
	if c := compareInstants(a, b); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

func fraction(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '.' {
			j := i + 1
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			return s[i+1 : j]
		}
	}
	return ""
}

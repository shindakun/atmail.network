package atmail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// MailView selects stored mail by placement.
type MailView string

// The views. All includes archived, trashed, and screened mail.
const (
	ViewInbox  MailView = "inbox"
	ViewOutbox MailView = "outbox"
	ViewAll    MailView = "all"
)

// ListMailOptions select a page of stored mail.
type ListMailOptions struct {
	// View defaults to inbox.
	View MailView
	// Labels must all be present. Use ViewAll to include hidden mail.
	Labels []string
	// Limit is 1 to 100; zero means 50.
	Limit int
	// Cursor continues a previous page with the same store, view, and labels.
	Cursor string
}

// MailPage is a page of stored mail, newest first.
type MailPage struct {
	Items  []PairSnapshot
	Cursor string
}

// List codes.
const (
	CodeInvalidMailView   Code = "InvalidMailView"
	CodeInvalidMailLimit  Code = "InvalidMailLimit"
	CodeInvalidMailLabels Code = "InvalidMailLabels"
	CodeInvalidMailCursor Code = "InvalidMailCursor"
	CodeMailNotFound      Code = "MailNotFound"
)

var (
	fixedLabels = []string{"archive", "trash", "screen"}
	uuidRE      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
)

// inDefaultView reports whether state shows in a placement's default view.
func inDefaultView(state map[string]any, placement string) bool {
	if str(state["placement"]) != placement {
		return false
	}
	for _, l := range arr(state["labels"]) {
		if slices.Contains(fixedLabels, str(l)) {
			return false
		}
	}
	return true
}

func hasLabels(state map[string]any, labels []string) bool {
	have := arr(state["labels"])
	for _, l := range labels {
		if !slices.Contains(have, any(l)) {
			return false
		}
	}
	return true
}

// sortKey is the time a pair sorts by in a view.
func sortKey(p PairSnapshot, view MailView) string {
	switch view {
	case ViewInbox:
		if t := str(obj(p.Mail.Value["received"])["receivedAt"]); t != "" {
			return t
		}
		return str(p.Mail.Value["storedAt"])
	case ViewOutbox:
		return str(p.State.Value["sentAt"])
	}
	return str(p.Mail.Value["storedAt"])
}

type cursor struct {
	Scope string `json:"s"`
	Time  string `json:"t"`
	Key   string `json:"k"`
}

func scope(store Store, view MailView, labels []string) string {
	return store.Space.String() + "|" + string(view) + "|" + strings.Join(labels, ",")
}

// listMail filters, sorts, and pages pairs, as the SDK's listMail does.
func listMail(store Store, pairs []PairSnapshot, opts ListMailOptions) (*MailPage, error) {
	view := opts.View
	if view == "" {
		view = ViewInbox
	}
	if view != ViewInbox && view != ViewOutbox && view != ViewAll {
		return nil, &Error{Code: CodeInvalidMailView}
	}
	limit := opts.Limit
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 100 {
		return nil, &Error{Code: CodeInvalidMailLimit}
	}
	if len(opts.Labels) > 100 {
		return nil, &Error{Code: CodeInvalidMailLabels}
	}
	labels := slices.Clone(opts.Labels)
	for _, l := range labels {
		if !slices.Contains(fixedLabels, l) && !uuidRE.MatchString(l) {
			return nil, &Error{Code: CodeInvalidMailLabels}
		}
	}
	slices.Sort(labels)
	labels = slices.Compact(labels)
	sc := scope(store, view, labels)

	var after *cursor
	if opts.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(opts.Cursor)
		var c cursor
		if err != nil || json.Unmarshal(raw, &c) != nil || c.Scope != sc || c.Key == "" {
			return nil, &Error{Code: CodeInvalidMailCursor}
		}
		after = &c
	}

	var match []PairSnapshot
	for _, p := range pairs {
		if (view == ViewAll || inDefaultView(p.State.Value, string(view))) && hasLabels(p.State.Value, labels) {
			match = append(match, p)
		}
	}
	// Newest first; ties by record key, descending.
	less := func(a, b PairSnapshot) bool {
		if c := compareInstants(sortKey(a, view), sortKey(b, view)); c != 0 {
			return c > 0
		}
		return a.Mail.RecordKey > b.Mail.RecordKey
	}
	sort.SliceStable(match, func(i, j int) bool { return less(match[i], match[j]) })
	start := 0
	if after != nil {
		mark := PairSnapshot{Mail: Snapshot{RecordKey: after.Key, Value: map[string]any{"storedAt": after.Time, "received": map[string]any{"receivedAt": after.Time}}}, State: Snapshot{Value: map[string]any{"sentAt": after.Time}}}
		start = sort.Search(len(match), func(i int) bool { return less(mark, match[i]) })
	}
	end := min(start+limit, len(match))
	page := &MailPage{Items: match[start:end]}
	if end < len(match) {
		last := match[end-1]
		raw, _ := json.Marshal(cursor{Scope: sc, Time: sortKey(last, view), Key: last.Mail.RecordKey})
		page.Cursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return page, nil
}

// ListMail returns a page of stored mail. It reads the store; it does not
// fetch or import mailbox deliveries.
func (c *Client) ListMail(ctx context.Context, opts ListMailOptions) (*MailPage, error) {
	pairs, err := c.ad.storePairs(ctx, c.store)
	if err != nil {
		return nil, err
	}
	return listMail(c.store, pairs, opts)
}

// GetMail returns the stored pair under a mail key, or nil when the store has
// none or it was deleted.
func (c *Client) GetMail(ctx context.Context, recordKey string) (*PairSnapshot, error) {
	snap, err := c.ad.getMail(ctx, c.store, recordKey)
	if err != nil || snap.Kind != MailPresent {
		return nil, err
	}
	return snap.Pair, nil
}

// HistorySource says where a history entry came from.
type HistorySource string

// The sources.
const (
	HistoryStored  HistorySource = "stored"
	HistoryContext HistorySource = "context"
	HistoryMissing HistorySource = "missing"
)

// HistoryEntry is one ancestor of a message.
type HistoryEntry struct {
	Ref    MessageRef
	Source HistorySource
	// Envelope is set for stored and context entries.
	Envelope map[string]any
	// SharedBy is the sender who forwarded a context entry.
	SharedBy syntax.DID
}

func refOf(v any) MessageRef {
	m := obj(v)
	return MessageRef{Sender: syntax.DID(str(m["sender"])), MessageID: str(m["messageId"]), EnvelopeCID: syntax.CID(linkString(m["envelopeCid"]))}
}

func refMatches(ref MessageRef, envelope map[string]any, cid syntax.CID) bool {
	c := obj(envelope["contents"])
	return ref.EnvelopeCID == cid && ref.Sender.String() == str(c["sender"]) && ref.MessageID == str(c["messageId"])
}

// ResolveHistory resolves a mail record's ancestors with only this account's
// reads, as the demo's history.ts does. A retained original wins only if its
// envelope CID matches exactly. Forwarded context fills the remaining entries,
// attributed to the sender who forwarded it.
func ResolveHistory(mail map[string]any, lookup func(recordKey string) (map[string]any, error)) ([]HistoryEntry, error) {
	env := obj(mail["envelope"])
	var refs []MessageRef
	for _, a := range arr(obj(env["contents"])["ancestors"]) {
		refs = append(refs, refOf(a))
	}
	originals := make([]map[string]any, len(refs))
	carriers := []map[string]any{mail}
	for i, ref := range refs {
		key, err := mailKey(ref.Sender, ref.MessageID)
		if err != nil {
			return nil, err
		}
		orig, err := lookup(key)
		if err != nil {
			return nil, err
		}
		if orig != nil && refMatches(ref, obj(orig["envelope"]), syntax.CID(linkString(orig["envelopeCid"]))) {
			originals[i] = orig
			carriers = append(carriers, orig)
		}
	}
	type fwd struct {
		envelope map[string]any
		sharedBy syntax.DID
	}
	forwarded := map[syntax.CID]fwd{}
	for _, carrier := range carriers {
		by := syntax.DID(str(obj(obj(carrier["envelope"])["contents"])["sender"]))
		for _, x := range arr(carrier["context"]) {
			candidate := obj(x)
			c, err := cidOf(candidate)
			if err != nil {
				continue
			}
			if _, seen := forwarded[c]; seen {
				continue
			}
			for _, ref := range refs {
				if refMatches(ref, candidate, c) {
					forwarded[c] = fwd{envelope: candidate, sharedBy: by}
					break
				}
			}
		}
	}
	out := make([]HistoryEntry, len(refs))
	for i, ref := range refs {
		switch f, ok := forwarded[ref.EnvelopeCID]; {
		case originals[i] != nil:
			out[i] = HistoryEntry{Ref: ref, Source: HistoryStored, Envelope: obj(originals[i]["envelope"])}
		case ok:
			out[i] = HistoryEntry{Ref: ref, Source: HistoryContext, Envelope: f.envelope, SharedBy: f.sharedBy}
		default:
			out[i] = HistoryEntry{Ref: ref, Source: HistoryMissing}
		}
	}
	return out, nil
}

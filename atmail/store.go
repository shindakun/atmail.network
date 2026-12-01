package atmail

import (
	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/validate"
)

// Store is an account's private store space.
type Store struct {
	OwnerDID syntax.DID
	Space    syntax.SpaceRef
}

func (s Store) check() error {
	r, err := syntax.ParseSpaceRef(s.Space.String())
	return rule(err == nil && r.SpaceType().String() == typeStore && r.SpaceAuthority() == s.OwnerDID, CodeInvalidStore)
}

// Snapshot is a record as read, with its CID.
type Snapshot struct {
	RecordKey string
	CID       syntax.CID
	Value     map[string]any
}

// PairSnapshot is a retained mail pair as read.
type PairSnapshot struct {
	Mail, State Snapshot
}

// MailSnapshot is what the store holds under a mail key.
type MailSnapshot struct {
	Kind MailKind
	Pair *PairSnapshot // Set when Kind is MailPresent.
}

// MailKind is the state of a mail key in the store.
type MailKind int

// The kinds.
const (
	MailAbsent MailKind = iota
	MailPresent
	MailDeleted
)

// copySave says what is known about an earlier attempt to save the sent copy.
type copySave int

const (
	copyNeverAttempted copySave = iota
	copyConfirmedUncommitted
	copyUncertain
)

// recordCheck is a precondition: the record's CID, or absence when expected
// is empty.
type recordCheck struct {
	collection string
	recordKey  string
	expected   syntax.CID
}

// write is one write of a plan.
type write struct {
	action    string // create, update, or delete
	recordKey string
	value     map[string]any
}

// suppression records that an identity was retained.
type suppression struct {
	sender    syntax.DID
	messageID string
	recipient syntax.DID
}

// storePlan is an atomic set of checks and writes in one store.
type storePlan struct {
	store         Store
	checks        []recordCheck
	writes        []write
	requiredBlobs []atdata.Blob
	suppression   *suppression
}

// retentionResult is a plan, or suppressed when the identity was deleted.
type retentionResult struct {
	suppressed bool
	plan       *storePlan
}

// mailAttachments are the blobs of an envelope and its context.
func mailAttachments(envelope map[string]any, context []any) []atdata.Blob {
	out := blobList(envelope["attachments"])
	for _, e := range context {
		out = append(out, blobList(obj(e)["attachments"])...)
	}
	return out
}

// planRetention plans first retention, or a merge into an existing pair, as
// store.ts planRetention does. A deleted identity is never recreated.
func planRetention(store Store, candidate *MailPair, snap MailSnapshot, save copySave) (*retentionResult, error) {
	if err := store.check(); err != nil {
		return nil, err
	}
	if err := validatePair(candidate, store.OwnerDID); err != nil {
		return nil, err
	}
	_, received := candidate.Mail["received"]
	_, sent := candidate.Mail["recipients"]
	if err := rule(received || sent, CodeMissingRetentionProvenance); err != nil {
		return nil, err
	}
	_, hasSentAt := candidate.State["sentAt"]
	if sent {
		if err := rule(hasSentAt, CodeMissingSentAt); err != nil {
			return nil, err
		}
	} else if err := rule(!hasSentAt && candidate.State["placement"] == "inbox", CodeInvalidImportState); err != nil {
		return nil, err
	}
	if snap.Kind == MailDeleted {
		return &retentionResult{suppressed: true}, nil
	}

	env := obj(candidate.Mail["envelope"])
	contents := obj(env["contents"])
	plan := &storePlan{
		store:         store,
		requiredBlobs: mailAttachments(env, arr(candidate.Mail["context"])),
		suppression: &suppression{
			sender:    syntax.DID(str(contents["sender"])),
			messageID: str(contents["messageId"]),
			recipient: store.OwnerDID,
		},
	}
	if snap.Kind == MailAbsent {
		if sent {
			if err := rule(save == copyNeverAttempted || save == copyConfirmedUncommitted, CodeUncertainCopySave); err != nil {
				return nil, err
			}
		}
		for _, v := range []map[string]any{candidate.Mail, candidate.State} {
			plan.checks = append(plan.checks, recordCheck{collection: str(v["$type"]), recordKey: candidate.RecordKey})
			plan.writes = append(plan.writes, write{action: "create", recordKey: candidate.RecordKey, value: v})
		}
		return &retentionResult{plan: plan}, nil
	}

	existing := snap.Pair
	if err := checkedPair(existing, store); err != nil {
		return nil, err
	}
	if err := rule(existing.Mail.RecordKey == candidate.RecordKey, CodeMailKeyMismatch); err != nil {
		return nil, err
	}
	if err := rule(linkString(existing.Mail.Value["envelopeCid"]) == linkString(candidate.Mail["envelopeCid"]), "EnvelopeConflict"); err != nil {
		return nil, err
	}
	mail, err := clone(existing.Mail.Value)
	if err != nil {
		return nil, err
	}
	state, err := clone(existing.State.Value)
	if err != nil {
		return nil, err
	}
	if received {
		if _, ok := mail["received"]; !ok {
			mail["received"] = candidate.Mail["received"]
		}
	}
	if sent {
		if cur, ok := mail["recipients"]; ok {
			a, errA := cidOf(map[string]any{"v": cur})
			b, errB := cidOf(map[string]any{"v": candidate.Mail["recipients"]})
			if err := rule(errA == nil && errB == nil && a == b, "RecipientsConflict"); err != nil {
				return nil, err
			}
		} else {
			mail["recipients"] = candidate.Mail["recipients"]
		}
		if cur, ok := state["sentAt"]; ok {
			if err := rule(cur == candidate.State["sentAt"], "SentAtConflict"); err != nil {
				return nil, err
			}
		} else {
			state["sentAt"] = candidate.State["sentAt"]
		}
	}
	if err := validatePair(&MailPair{RecordKey: candidate.RecordKey, Mail: mail, State: state}, store.OwnerDID); err != nil {
		return nil, err
	}
	// Guard both records even when one is unchanged, so neither half is
	// recreated if the pair is deleted concurrently.
	plan.checks = append(plan.checks,
		recordCheck{collection: collMail, recordKey: candidate.RecordKey, expected: existing.Mail.CID},
		recordCheck{collection: collState, recordKey: candidate.RecordKey, expected: existing.State.CID})
	for _, pv := range []struct {
		value    map[string]any
		observed syntax.CID
	}{{mail, existing.Mail.CID}, {state, existing.State.CID}} {
		c, err := cidOf(pv.value)
		if err != nil {
			return nil, err
		}
		if c != pv.observed {
			plan.writes = append(plan.writes, write{action: "update", recordKey: candidate.RecordKey, value: pv.value})
		}
	}
	return &retentionResult{plan: plan}, nil
}

// checkedPair validates a pair as read from the store.
func checkedPair(p *PairSnapshot, store Store) error {
	if err := rule(p.Mail.RecordKey == p.State.RecordKey, CodeMailKeyMismatch); err != nil {
		return err
	}
	for _, s := range []Snapshot{p.Mail, p.State} {
		if err := check(s.Value, validate.Context{RecordKey: s.RecordKey, OwnerDID: store.OwnerDID.String()}); err != nil {
			return err
		}
		c, err := cidOf(s.Value)
		if err != nil || c != s.CID {
			return &Error{Code: "SnapshotCidMismatch"}
		}
	}
	return validatePair(&MailPair{RecordKey: p.Mail.RecordKey, Mail: p.Mail.Value, State: p.State.Value}, store.OwnerDID)
}

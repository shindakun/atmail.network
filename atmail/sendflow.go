package atmail

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// SentMessage is the result of a send.
type SentMessage struct {
	RecordKey   string
	EnvelopeCID syntax.CID
	// Suppressed is true when the sent copy had been deleted and was
	// deliberately not recreated.
	Suppressed bool
}

// SendCheckpoint is the recovery data of one send. It is local, never a
// record. Persist it with CheckpointStore and pass it to ResumeSend after a
// SendError.
type SendCheckpoint struct {
	Version           int
	Store             syntax.SpaceRef
	Prepared          PreparedSend
	Blobs             []AttachmentData
	Publications      []Publication
	Copy              *MailPair
	CopySaveAttempted bool
	Result            *SentMessage
}

// CheckpointStore persists checkpoints. SaveCheckpoint must be durable when
// it returns.
type CheckpointStore interface {
	SaveCheckpoint(ctx context.Context, cp *SendCheckpoint) error
}

// SendError is a send that stopped. Resume it with ResumeSend and
// Checkpoint; never start a new send for the same message.
type SendError struct {
	Checkpoint *SendCheckpoint
	Err        error
}

func (e *SendError) Error() string {
	return fmt.Sprintf("atmail: send stopped; resume with ResumeSend: %v", e.Err)
}

func (e *SendError) Unwrap() error { return e.Err }

// validateCheckpoint checks recovery data before any network side effect, as
// send-workflow.ts validateCheckpoint does.
func validateCheckpoint(store Store, cp *SendCheckpoint) error {
	if err := rule(cp.Version == 1, CodeUnsupportedCheckpoint); err != nil {
		return err
	}
	if err := rule(cp.Store == store.Space, CodeCheckpointStoreMismatch); err != nil {
		return err
	}
	if err := rule(cp.Prepared.sender() == store.OwnerDID, CodeSenderMismatch); err != nil {
		return err
	}
	if err := validatePreparedSend(&cp.Prepared); err != nil {
		return err
	}
	if err := validatePublications(&cp.Prepared, cp.Publications); err != nil {
		return err
	}
	attachments := mailAttachments(cp.Prepared.Envelope, sentContext(&cp.Prepared))
	if err := rule(len(cp.Blobs) == len(attachments), CodeAttachmentCoverage); err != nil {
		return err
	}
	for i, b := range attachments {
		s := cp.Blobs[i]
		if err := rule(b.Ref.String() == s.Blob.Ref.String() && b.MimeType == s.Blob.MimeType && b.Size == s.Blob.Size, CodeBlobReferenceMismatch); err != nil {
			return err
		}
		if err := checkBlob(b, s.Bytes); err != nil {
			return err
		}
	}
	if cp.Copy != nil {
		want, err := createSentCopy(&cp.Prepared, cp.Publications, str(cp.Copy.Mail["storedAt"]))
		if err != nil {
			return err
		}
		a, errA := cidOf(map[string]any{"m": want.Mail, "s": want.State})
		b, errB := cidOf(map[string]any{"m": cp.Copy.Mail, "s": cp.Copy.State})
		if err := rule(errA == nil && errB == nil && a == b && want.RecordKey == cp.Copy.RecordKey, CodeInvalidCheckpoint); err != nil {
			return err
		}
	} else if err := rule(!cp.CopySaveAttempted && cp.Result == nil, CodeInvalidCheckpoint); err != nil {
		return err
	}
	if cp.Result != nil {
		return rule(cp.Result.RecordKey == cp.Prepared.RecordKey && cp.Result.EnvelopeCID == cp.Prepared.EnvelopeCID, CodeInvalidCheckpoint)
	}
	return nil
}

// runSend publishes, saves the sent copy, and records the result, saving
// the checkpoint after every step, as send-workflow.ts runSend does.
func runSend(ctx context.Context, ad adapter, store Store, cp *SendCheckpoint, save CheckpointStore, now func() time.Time) (*SentMessage, error) {
	if err := validateCheckpoint(store, cp); err != nil {
		return nil, &SendError{Checkpoint: cp, Err: err}
	}
	persist := func() error {
		if save == nil {
			return nil
		}
		return save.SaveCheckpoint(ctx, cp)
	}
	fail := func(err error) (*SentMessage, error) { return nil, &SendError{Checkpoint: cp, Err: err} }

	if err := persist(); err != nil {
		return fail(err)
	}
	if cp.Result != nil {
		return cp.Result, nil
	}
	for _, d := range cp.Prepared.Deliveries {
		if published(cp.Publications, d.URI) {
			continue
		}
		var blobs []AttachmentData
		for _, b := range cp.Blobs {
			for _, need := range mailAttachments(obj(d.Value["envelope"]), arr(d.Value["context"])) {
				if need.Ref.String() == b.Blob.Ref.String() {
					blobs = append(blobs, b)
					break
				}
			}
		}
		pub, err := ad.publishDelivery(ctx, d, blobs)
		if err != nil {
			return fail(err)
		}
		if err := rule(pub.URI == d.URI && pub.CID == d.CID, CodePublicationMismatch); err != nil {
			return fail(err)
		}
		if err := validatePublications(&cp.Prepared, []Publication{pub}); err != nil {
			return fail(err)
		}
		cp.Publications = append(cp.Publications, pub)
		if err := persist(); err != nil {
			return fail(err)
		}
	}
	if cp.Copy == nil {
		sent, err := createSentCopy(&cp.Prepared, cp.Publications, isoTime(now()))
		if err != nil {
			return fail(err)
		}
		cp.Copy = sent
		if err := persist(); err != nil {
			return fail(err)
		}
	}

	snap, err := ad.getMail(ctx, store, cp.Prepared.RecordKey)
	if err != nil {
		return fail(err)
	}
	save2 := copyNeverAttempted
	if cp.CopySaveAttempted {
		save2 = copyUncertain
	}
	retention, err := planRetention(store, cp.Copy, snap, save2)
	if err != nil {
		return fail(err)
	}
	if !retention.suppressed && len(retention.plan.writes) > 0 {
		previous := cp.CopySaveAttempted
		cp.CopySaveAttempted = true
		if err := persist(); err != nil {
			cp.CopySaveAttempted = previous
			return fail(err)
		}
		if err := ad.commit(ctx, retention.plan, cp.Blobs); err != nil {
			if CodeOf(err) == CodeWriteConflict {
				cp.CopySaveAttempted = previous
				_ = persist()
			}
			return fail(err)
		}
	}
	cp.Result = &SentMessage{RecordKey: cp.Prepared.RecordKey, EnvelopeCID: cp.Prepared.EnvelopeCID, Suppressed: retention.suppressed}
	if err := persist(); err != nil {
		return fail(err)
	}
	return cp.Result, nil
}

func published(pubs []Publication, uri string) bool {
	for _, p := range pubs {
		if p.URI == uri {
			return true
		}
	}
	return false
}

// errNotFound reports an absent record from an adapter read.
var errNotFound = errors.New("not found")

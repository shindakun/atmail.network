package atmail

import (
	"fmt"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/validate"
)

// AuthenticatedDelivery is a delivery read and verified through Spaces. Its
// URI, CID, and value come from the verified read, not from the record.
type AuthenticatedDelivery struct {
	URI   string
	CID   syntax.CID
	Value map[string]any
}

// importOptions are the recipient's context for inspection.
type importOptions struct {
	owner      syntax.DID
	mailbox    syntax.SpaceRef
	limits     map[string]any
	receivedAt time.Time
	read       bool
	labels     []string
}

// parseDeliveryURI splits a delivery URI into its mailbox, writer, and key.
func parseDeliveryURI(uri string) (mailbox syntax.SpaceRef, writer syntax.DID, rkey string, err error) {
	u, err := syntax.ParseSpaceURI(uri)
	if err != nil || strings.Count(uri, "/") != 6 || u.Collection().String() != collDelivery || u.Repo() == "" || u.RecordKey() == "" {
		return "", "", "", &Error{Code: CodeInvalidDeliveryURI}
	}
	i := strings.Index(uri, "/"+u.Repo().String()+"/")
	mailbox, err = syntax.ParseSpaceRef(uri[:i])
	if err != nil {
		return "", "", "", &Error{Code: CodeInvalidDeliveryURI, Err: err}
	}
	return mailbox, syntax.DID(u.Repo().String()), u.RecordKey().String(), nil
}

// inspectDelivery checks an authenticated delivery and builds the pair to
// retain, as receive.ts inspectDelivery does.
func inspectDelivery(src *AuthenticatedDelivery, opts importOptions) (*MailPair, error) {
	if err := requireMailbox(opts.mailbox, opts.owner); err != nil {
		return nil, err
	}
	mailbox, writer, rkey, err := parseDeliveryURI(src.URI)
	if err != nil {
		return nil, err
	}
	if err := rule(mailbox == opts.mailbox, CodeMailboxAuthorityMismatch); err != nil {
		return nil, err
	}
	delivery, err := clone(src.Value)
	if err != nil {
		return nil, err
	}
	if err := check(delivery, validate.Context{RecordKey: rkey, AuthorDID: writer.String(), Space: opts.mailbox.String(), Limits: opts.limits}); err != nil {
		return nil, err
	}
	c, err := cidOf(delivery)
	if err != nil {
		return nil, err
	}
	if err := rule(c == src.CID, CodeDeliveryCidMismatch); err != nil {
		return nil, err
	}
	envelope := obj(delivery["envelope"])
	key, err := mailKey(writer, str(obj(envelope["contents"])["messageId"]))
	if err != nil {
		return nil, err
	}
	receivedAt := isoTime(opts.receivedAt)
	state := map[string]any{"$type": collState, "read": opts.read, "placement": "inbox", "labels": anyStrings(opts.labels)}
	if err := check(state, validate.Context{RecordKey: key, Envelope: envelope}); err != nil {
		return nil, err
	}
	deliveryLink, err := link(src.CID)
	if err != nil {
		return nil, err
	}
	mail := map[string]any{
		"$type":       collMail,
		"envelope":    envelope,
		"envelopeCid": delivery["envelopeCid"],
		"storedAt":    receivedAt,
		"received": map[string]any{
			"sender":      writer.String(),
			"deliveryUri": src.URI,
			"deliveryCid": deliveryLink,
			"receivedAt":  receivedAt,
		},
	}
	if ctx := arr(delivery["context"]); len(ctx) > 0 {
		mail["context"] = ctx
	}
	if err := check(mail, validate.Context{RecordKey: key, OwnerDID: opts.owner.String()}); err != nil {
		return nil, err
	}
	return &MailPair{RecordKey: key, Mail: mail, State: state}, nil
}

// readAttachments fetches blobs serially and checks each.
func readAttachments(blobs []atdata.Blob, read func(atdata.Blob) ([]byte, error)) ([]AttachmentData, error) {
	var out []AttachmentData
	for _, b := range blobs {
		data, err := read(b)
		if err != nil {
			return nil, fmt.Errorf("atmail: read blob %s: %w", b.Ref, err)
		}
		if err := checkBlob(b, data); err != nil {
			return nil, err
		}
		out = append(out, AttachmentData{Blob: b, Bytes: data})
	}
	return out, nil
}

package atmail

import (
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/validate"
)

// AttachmentInput is a file to attach.
type AttachmentInput struct {
	Name     string
	MimeType string
	Bytes    []byte
}

// AttachmentData is a blob reference with its bytes.
type AttachmentData struct {
	Blob  atdata.Blob
	Bytes []byte
}

// MessageRef names an earlier message in a thread.
type MessageRef struct {
	Sender      syntax.DID
	MessageID   string
	EnvelopeCID syntax.CID
}

// ComposeInput is a new message. Recipients are DIDs or handles; Send
// resolves handles first.
type ComposeInput struct {
	To, Cc, Bcc []string
	Subject     string
	// Text is the Markdown body.
	Text        string
	Attachments []AttachmentInput
	Ancestors   []MessageRef
}

// Role is a recipient's role.
type Role string

// The roles.
const (
	RoleTo  Role = "to"
	RoleCc  Role = "cc"
	RoleBcc Role = "bcc"
)

// SentRecipient is one recipient of a sent message.
type SentRecipient struct {
	DID  syntax.DID
	Role Role
}

// draft is a draft record and the bytes of its attachments.
type draft struct {
	recordKey string
	value     map[string]any
	blobs     []AttachmentData
}

func dedupe(list []string) []string {
	var out []string
	for _, s := range list {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func without(list, drop []string) []string {
	var out []string
	for _, s := range list {
		if !slices.Contains(drop, s) {
			out = append(out, s)
		}
	}
	return out
}

// createDraft builds a draft record from input, as compose.ts createDraft
// does. Recipients must already be DIDs.
func createDraft(input ComposeInput, recordKey string, now time.Time) (*draft, error) {
	c := validate.Ceilings
	if err := rule(int64(len(input.Attachments)) <= c.MaxAttachments, CodeTooManyAttachments); err != nil {
		return nil, err
	}
	var total int64
	for _, a := range input.Attachments {
		if int64(len(a.Bytes)) > c.MaxAttachmentBytes {
			return nil, &Error{Code: CodeAttachmentTooLarge}
		}
		total += int64(len(a.Bytes))
	}
	if err := rule(total <= c.MaxTotalAttachmentBytes, CodeAttachmentsTooLarge); err != nil {
		return nil, err
	}

	var blobs []AttachmentData
	attachments := []any{}
	files := []any{}
	for i, a := range input.Attachments {
		data := slices.Clone(a.Bytes)
		ref, err := blobRef(data, a.MimeType)
		if err != nil {
			return nil, err
		}
		blobs = append(blobs, AttachmentData{Blob: ref, Bytes: data})
		attachments = append(attachments, ref)
		files = append(files, map[string]any{"attachment": int64(i), "name": a.Name})
	}

	to := dedupe(input.To)
	cc := without(dedupe(input.Cc), input.To)
	bcc := without(without(dedupe(input.Bcc), to), cc)
	contents := map[string]any{
		"to":      anyStrings(to),
		"cc":      anyStrings(cc),
		"subject": input.Subject,
		"body":    map[string]any{"$type": collMarkdown, "text": input.Text},
		"files":   files,
	}
	if input.Ancestors != nil {
		ancestors := []any{}
		for _, ref := range input.Ancestors {
			l, err := link(ref.EnvelopeCID)
			if err != nil {
				return nil, err
			}
			ancestors = append(ancestors, map[string]any{
				"sender": ref.Sender.String(), "messageId": ref.MessageID, "envelopeCid": l,
			})
		}
		contents["ancestors"] = ancestors
	}
	ts := isoTime(now)
	value := map[string]any{
		"$type":       collDraft,
		"contents":    contents,
		"attachments": attachments,
		"bcc":         anyStrings(bcc),
		"createdAt":   ts,
		"updatedAt":   ts,
	}
	if err := check(value, validate.Context{RecordKey: recordKey}); err != nil {
		return nil, err
	}
	return &draft{recordKey: recordKey, value: value, blobs: blobs}, nil
}

// FinalizedMessage is a message ready to send.
type FinalizedMessage struct {
	Envelope    map[string]any
	EnvelopeCID syntax.CID
	// RecordKey is the mail key of the sender and message ID.
	RecordKey  string
	Recipients []SentRecipient
}

// finalizeDraft turns a draft into a message from sender, as compose.ts
// finalizeDraft does. Each call starts a new send with a new message ID.
func finalizeDraft(d *draft, sender syntax.DID, messageID string, now time.Time) (*FinalizedMessage, error) {
	if err := check(d.value, validate.Context{RecordKey: d.recordKey}); err != nil {
		return nil, err
	}
	src := obj(d.value["contents"])
	contents := map[string]any{}
	for k, v := range src {
		if k != "$type" {
			contents[k] = v
		}
	}
	contents["messageId"] = messageID
	contents["sender"] = sender.String()
	contents["createdAt"] = isoTime(now)
	envelope := map[string]any{
		"$type":       collEnvelope,
		"contents":    contents,
		"attachments": d.value["attachments"],
	}
	envelope, err := clone(envelope)
	if err != nil {
		return nil, err
	}
	if err := check(envelope, validate.Context{}); err != nil {
		return nil, err
	}

	var recipients []SentRecipient
	add := func(role Role, list []any) {
		for _, x := range list {
			did := syntax.DID(str(x))
			if !slices.ContainsFunc(recipients, func(r SentRecipient) bool { return r.DID == did }) {
				recipients = append(recipients, SentRecipient{DID: did, Role: role})
			}
		}
	}
	add(RoleTo, arr(src["to"]))
	add(RoleCc, arr(src["cc"]))
	add(RoleBcc, arr(d.value["bcc"]))
	if err := rule(len(recipients) > 0 && len(recipients) <= maxRecipients, CodeInvalidRecipientCount); err != nil {
		return nil, err
	}

	envCID, err := cidOf(envelope)
	if err != nil {
		return nil, err
	}
	key, err := encoding.MailKey(sender, messageID)
	if err != nil {
		return nil, err
	}
	return &FinalizedMessage{Envelope: envelope, EnvelopeCID: envCID, RecordKey: key, Recipients: recipients}, nil
}

// recipientsValue is the sent copy's recipients list.
func recipientsValue(rs []SentRecipient) []any {
	out := make([]any, len(rs))
	for i, r := range rs {
		out[i] = map[string]any{"did": r.DID.String(), "role": string(r.Role)}
	}
	return out
}

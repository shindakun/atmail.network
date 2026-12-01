package atmail

import (
	"crypto/rand"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/validate"
)

// Collections.
const (
	collMail       = "network.atmail.mail"
	collState      = "network.atmail.state"
	collDelivery   = "network.atmail.delivery"
	collEnvelope   = "network.atmail.envelope"
	collDraft      = "network.atmail.draft"
	collMarkdown   = "network.atmail.markdown"
	collRetention  = "network.atmail.adapter.retention"
	collAttempt    = "network.atmail.adapter.publicationAttempt"
	collPublished  = "network.atmail.adapter.publication"
	typeMailbox    = "network.atmail.mailbox"
	typeStore      = "network.atmail.store"
	maxRecipients  = 100
	timestampLayer = "2006-01-02T15:04:05.000Z"
)

// now formats t as JavaScript toISOString does: UTC, milliseconds, Z.
func isoTime(t time.Time) string { return t.UTC().Format(timestampLayer) }

// newUUID returns a random UUIDv4 in lowercase.
func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms.
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// link returns a CID link for a CID string.
func link(s syntax.CID) (atdata.CIDLink, error) {
	c, err := cid.Decode(s.String())
	if err != nil {
		return atdata.CIDLink{}, err
	}
	return atdata.CIDLink(c), nil
}

// linkString returns the CID string of a CID link value, or "".
func linkString(v any) string {
	switch l := v.(type) {
	case atdata.CIDLink:
		return l.String()
	case *atdata.CIDLink:
		if l != nil {
			return l.String()
		}
	}
	return ""
}

// cidOf returns the record CID of a data-model map.
func cidOf(v map[string]any) (syntax.CID, error) { return encoding.RecordCID(v) }

// clone deep-copies a data-model value through its CBOR encoding.
func clone(v map[string]any) (map[string]any, error) {
	b, err := encoding.Encode(v)
	if err != nil {
		return nil, err
	}
	return atdata.UnmarshalCBOR(b)
}

// fromJSON reads atproto JSON into a data-model map.
func fromJSON(b []byte) (map[string]any, error) { return encoding.FromLexJSON(b) }

// check validates a value with package validate.
func check(v map[string]any, ctx validate.Context) error { return validate.Value(v, ctx) }

// blobRef returns the blob reference for bytes.
func blobRef(data []byte, mimeType string) (atdata.Blob, error) {
	c, err := encoding.BlobCID(data)
	if err != nil {
		return atdata.Blob{}, err
	}
	l, err := link(c)
	if err != nil {
		return atdata.Blob{}, err
	}
	return atdata.Blob{Ref: l, MimeType: mimeType, Size: int64(len(data))}, nil
}

// checkBlob requires data to match blob's size and CID.
func checkBlob(blob atdata.Blob, data []byte) error {
	if int64(len(data)) != blob.Size {
		return &Error{Code: CodeBlobSizeMismatch}
	}
	c, err := encoding.BlobCID(data)
	if err != nil || c.String() != blob.Ref.String() {
		return &Error{Code: CodeBlobCidMismatch}
	}
	return nil
}

// Small accessors for data-model maps.
func obj(v any) map[string]any { m, _ := v.(map[string]any); return m }
func arr(v any) []any          { a, _ := v.([]any); return a }
func str(v any) string         { s, _ := v.(string); return s }

// strings converts a list of strings to data-model form.
func anyStrings(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}

// blobs returns the blob values in a list.
func blobList(v any) []atdata.Blob {
	var out []atdata.Blob
	for _, x := range arr(v) {
		if b, ok := x.(atdata.Blob); ok {
			out = append(out, b)
		}
	}
	return out
}

// mailKey is encoding.MailKey.
func mailKey(sender syntax.DID, messageID string) (string, error) {
	return encoding.MailKey(sender, messageID)
}

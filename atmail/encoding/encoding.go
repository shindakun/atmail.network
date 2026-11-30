// Package encoding implements Atmail's canonical encodings: DRISL-CBOR,
// record and blob CIDs, the mail key, and encoded size (spec §5.1, §5.3.1).
package encoding

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	cbor "github.com/ipfs/go-ipld-cbor"
	"github.com/multiformats/go-multihash"
)

const (
	codecDagCBOR = 0x71
	codecRaw     = 0x55
)

// FromLexJSON decodes Lex JSON into data-model values. $link becomes a CID
// link, $bytes becomes bytes, and blob objects become blobs.
func FromLexJSON(b []byte) (map[string]any, error) {
	return atdata.UnmarshalJSON(b)
}

// Encode returns the canonical DRISL-CBOR encoding of a data-model object.
func Encode(v map[string]any) ([]byte, error) {
	return atdata.MarshalCBOR(v)
}

// EncodedSize returns the length of Encode(v). Spec size limits use it.
func EncodedSize(v map[string]any) (int, error) {
	b, err := Encode(v)
	return len(b), err
}

// RecordCID returns the CIDv1 (dag-cbor, SHA-256) of a data-model object.
func RecordCID(v map[string]any) (syntax.CID, error) {
	b, err := Encode(v)
	if err != nil {
		return "", err
	}
	return sum(codecDagCBOR, b)
}

// BlobCID returns the CIDv1 (raw, SHA-256) of attachment bytes.
func BlobCID(b []byte) (syntax.CID, error) {
	return sum(codecRaw, b)
}

// MailKey returns lowercaseHex(SHA256(DRISL-CBOR([sender, messageID]))),
// the shared record key of a mail and state pair.
func MailKey(sender syntax.DID, messageID string) (string, error) {
	b, err := cbor.DumpObject([]string{sender.String(), messageID})
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}

func sum(codec uint64, b []byte) (syntax.CID, error) {
	c, err := cid.V1Builder{Codec: codec, MhType: multihash.SHA2_256}.Sum(b)
	if err != nil {
		return "", err
	}
	return syntax.CID(c.String()), nil
}

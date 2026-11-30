package encoding_test

import (
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/internal/conformance"
)

type canonical struct {
	Vectors []struct {
		ID            string          `json:"id"`
		Value         json.RawMessage `json:"value"`
		EncodedHex    string          `json:"encodedHex"`
		EncodedLength int             `json:"encodedLength"`
		CID           string          `json:"cid"`
	} `json:"vectors"`
	MailKeys []struct {
		ID         string `json:"id"`
		Sender     string `json:"sender"`
		MessageID  string `json:"messageId"`
		EncodedHex string `json:"encodedHex"`
		Key        string `json:"key"`
	} `json:"mailKeys"`
}

func load(t *testing.T) canonical {
	t.Helper()
	b, err := conformance.Read("canonical.json")
	if err != nil {
		t.Fatal(err)
	}
	var c canonical
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestVectors(t *testing.T) {
	c := load(t)
	if len(c.Vectors) != 7 {
		t.Fatalf("found %d vectors, want 7", len(c.Vectors))
	}
	for _, v := range c.Vectors {
		t.Run(v.ID, func(t *testing.T) {
			value, err := encoding.FromLexJSON(v.Value)
			if err != nil {
				t.Fatal(err)
			}
			b, err := encoding.Encode(value)
			if err != nil {
				t.Fatal(err)
			}
			if got := hex.EncodeToString(b); got != v.EncodedHex {
				t.Errorf("encoding mismatch\n got %s\nwant %s", got, v.EncodedHex)
			}
			if len(b) != v.EncodedLength {
				t.Errorf("length %d, want %d", len(b), v.EncodedLength)
			}
			cid, err := encoding.RecordCID(value)
			if err != nil {
				t.Fatal(err)
			}
			if string(cid) != v.CID {
				t.Errorf("cid %s, want %s", cid, v.CID)
			}
		})
	}
}

func TestMailKeys(t *testing.T) {
	c := load(t)
	if len(c.MailKeys) != 3 {
		t.Fatalf("found %d mail keys, want 3", len(c.MailKeys))
	}
	for _, k := range c.MailKeys {
		t.Run(k.ID, func(t *testing.T) {
			got, err := encoding.MailKey(syntax.DID(k.Sender), k.MessageID)
			if err != nil {
				t.Fatal(err)
			}
			if got != k.Key {
				t.Errorf("key %s, want %s", got, k.Key)
			}
		})
	}
}

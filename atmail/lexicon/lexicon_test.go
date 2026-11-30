package lexicon_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/atdata"

	"github.com/shindakun/atmail.network/atmail/lexicon"
	"github.com/shindakun/atmail.network/internal/conformance"
)

func TestLoad(t *testing.T) {
	c, err := lexicon.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := len(c.IDs()); got != 11 {
		t.Fatalf("loaded %d Lexicons, want 11: %v", got, c.IDs())
	}
}

// TestCases checks the expect.lexicon outcome of every record case.
func TestCases(t *testing.T) {
	c, err := lexicon.Load()
	if err != nil {
		t.Fatal(err)
	}
	cases, err := conformance.Cases()
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 143 {
		t.Fatalf("found %d cases, want 143", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.ID, func(t *testing.T) {
			value, err := atdata.UnmarshalJSON(tc.Value)
			if err == nil {
				err = c.Validate(value, tc.Context.RecordKey)
			}
			if tc.Expect.Lexicon && err != nil {
				t.Errorf("want Lexicon-valid, got %v", err)
			}
			if !tc.Expect.Lexicon && err == nil {
				t.Error("want Lexicon-invalid, got valid")
			}
		})
	}
}

// TestDeliveryURI covers gap G20: received.deliveryUri accepts a Spaces
// record URI, which indigo's at-uri format rejects.
func TestDeliveryURI(t *testing.T) {
	c, err := lexicon.Load()
	if err != nil {
		t.Fatal(err)
	}
	cases, err := conformance.Cases()
	if err != nil {
		t.Fatal(err)
	}
	var base conformance.Case
	for _, tc := range cases {
		if tc.ID == "valid-mail" {
			base = tc
		}
	}
	for uri, ok := range map[string]bool{
		"at:space/did:example:bob/network.atmail.mailbox/self/did:example:alice/network.atmail.delivery/abc": true,
		"at://did:example:alice/network.atmail.delivery/abc":                                                 true,
		"at:space/did:example:bob/network.atmail.mailbox/self":                                               false,
		"not a uri": false,
	} {
		value, err := atdata.UnmarshalJSON(base.Value)
		if err != nil {
			t.Fatal(err)
		}
		value["received"].(map[string]any)["deliveryUri"] = uri
		err = c.Validate(value, base.Context.RecordKey)
		if ok && err != nil {
			t.Errorf("%q: want valid, got %v", uri, err)
		}
		if !ok && err == nil {
			t.Errorf("%q: want invalid", uri)
		}
	}
}

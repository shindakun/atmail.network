package validate_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/shindakun/atmail.network/atmail/encoding"
	"github.com/shindakun/atmail.network/atmail/validate"
	"github.com/shindakun/atmail.network/internal/conformance"
)

func context(t *testing.T, c conformance.Context) validate.Context {
	t.Helper()
	ctx := validate.Context{
		RecordKey: c.RecordKey,
		OwnerDID:  c.OwnerDID,
		AuthorDID: c.AuthorDID,
		Space:     c.Space,
	}
	var err error
	if len(c.Limits) > 0 {
		if ctx.Limits, err = encoding.FromLexJSON(c.Limits); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.Envelope) > 0 {
		if ctx.Envelope, err = encoding.FromLexJSON(c.Envelope); err != nil {
			t.Fatal(err)
		}
	}
	return ctx
}

// check runs one value and compares it with the fixture outcome.
func check(t *testing.T, raw json.RawMessage, ctx validate.Context, expect conformance.Expect) {
	t.Helper()
	value, err := encoding.FromLexJSON(raw)
	if err == nil {
		err = validate.Value(value, ctx)
	}
	var rule *validate.Error
	isRule := errors.As(err, &rule)
	switch {
	case !expect.Lexicon:
		if err == nil || isRule {
			t.Errorf("want Lexicon-invalid, got %v", err)
		}
	case !expect.Atmail:
		if !isRule || string(rule.Code) != expect.Code {
			t.Errorf("want %s, got %v", expect.Code, err)
		}
	default:
		if err != nil {
			t.Errorf("want valid, got %v", err)
		}
	}
}

func TestCases(t *testing.T) {
	cases, err := conformance.Cases()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.ID, func(t *testing.T) {
			check(t, tc.Value, context(t, tc.Context), tc.Expect)
		})
	}
}

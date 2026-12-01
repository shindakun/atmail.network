package token

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/shindakun/atmail.network/internal/conformance"
)

func TestVectors(t *testing.T) {
	b, err := conformance.Read("spaces/token.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []struct {
			Name   string `json:"name"`
			Token  string `json:"token"`
			Expect struct {
				OK      bool            `json:"ok"`
				Message string          `json:"message"`
				Iss     json.RawMessage `json:"iss"`
				Sub     string          `json:"sub"`
				Sig     string          `json:"sig"`
				Iat     float64         `json:"iat"`
				Exp     float64         `json:"exp"`
				JTI     string          `json:"jti"`
				CnfKid  string          `json:"cnfKid"`
			} `json:"expect"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no token vectors")
	}
	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			got, err := ParseCredential(c.Token)
			if !c.Expect.OK {
				if !errors.Is(err, ErrToken) {
					t.Fatalf("got %v; upstream: %s", err, c.Expect.Message)
				}
				return
			}
			if err != nil {
				t.Fatalf("upstream accepts: %v", err)
			}
			e := c.Expect
			// Iss holds iss only when it is a string.
			var iss string
			_ = json.Unmarshal(e.Iss, &iss)
			if got.Iss != iss || hex.EncodeToString(got.Signature) != e.Sig || got.Sub != e.Sub || got.JTI != e.JTI || got.KeyID != e.CnfKid ||
				got.IssuedAt.Unix() != int64(e.Iat) || got.ExpiresAt.Unix() != int64(e.Exp) || got.Raw != c.Token {
				t.Fatalf("got %+v, upstream %+v", got, e)
			}
		})
	}
}

func encode(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

func token(header, payload any) string { return encode(header) + "." + encode(payload) + ".c2ln" }

var (
	header  = map[string]any{"alg": "ES256", "typ": CredentialTyp, "kid": Kid}
	payload = map[string]any{"iss": "did:example:bob", "sub": "at:space/x", "cnf": map[string]any{"kid": "did:key:zDnaExample"}, "iat": 1795000000, "exp": 1795000600, "jti": "j"}
)

func with(m map[string]any, k string, v any) map[string]any {
	out := map[string]any{}
	for key, val := range m {
		out[key] = val
	}
	if v == nil {
		delete(out, k)
	} else {
		out[k] = v
	}
	return out
}

// Cases the vectors do not reach.
func TestEdges(t *testing.T) {
	c, err := ParseCredential(token(header, payload))
	if err != nil {
		t.Fatal(err)
	}
	if want := encode(header) + "." + encode(payload); string(c.SigningInput) != want || string(c.Signature) != "sig" {
		t.Fatalf("signing input %q, signature %q", c.SigningInput, c.Signature)
	}
	for name, tok := range map[string]string{
		"empty":     "",
		"one part":  "x",
		"bad b64":   encode(header) + ".!!!.c2ln",
		"bad json":  encode(header) + "." + base64.RawURLEncoding.EncodeToString([]byte("{")) + ".c2ln",
		"iss empty": token(header, with(payload, "iss", "")),
	} {
		if _, err := ParseCredential(tok); !errors.Is(err, ErrToken) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestReusable(t *testing.T) {
	c, err := ParseCredential(token(header, payload))
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Unix(1795000600, 0)
	if !c.Reusable(exp.Add(-11 * time.Second)) {
		t.Error("11 s left is not reusable")
	}
	if c.Reusable(exp.Add(-10 * time.Second)) {
		t.Error("10 s left is reusable")
	}
	if c.Reusable(exp.Add(time.Second)) {
		t.Error("expired is reusable")
	}
}

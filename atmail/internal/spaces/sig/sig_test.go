package sig

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/shindakun/atmail.network/atmail/internal/sf"
)

func TestDecodeBase64(t *testing.T) {
	ok := map[string][]byte{
		"":         {},
		"AAEC":     {0, 1, 2},
		"AAE=":     {0, 1},
		"AAE":      {0, 1},
		"AA==":     {0},
		"AA":       {0},
		"AB==":     {0}, // Unused bits are ignored.
		"AAF":      {0, 1},
		"/+/+":     {0xff, 0xef, 0xfe},
		"AAECAw==": {0, 1, 2, 3},
	}
	for in, want := range ok {
		got, err := DecodeBase64(in)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%q: %x, %v; want %x", in, got, err, want)
		}
	}
	for _, in := range []string{"A", "AAAAA", "AA=", "AAA==", "AA=A", "=AAA", "AAAA=", "-_AA", "AA AA"} {
		if got, err := DecodeBase64(in); err == nil {
			t.Errorf("%q: decoded to %x", in, got)
		}
	}
}

func TestTrim(t *testing.T) {
	tests := map[string]string{
		" \t\r\n\v\fx \xa0": "x",
		"x":                 "x",
		"":                  "",
		" ":                 "",
		"\u0085x":           "\u0085x", // NEL is not JavaScript whitespace.
		"a b":               "a b",
	}
	for in, want := range tests {
		if got := trim(in); got != want {
			t.Errorf("trim(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestField(t *testing.T) {
	h := http.Header{}
	if _, ok := Field(h, "x"); ok {
		t.Fatal("absent field found")
	}
	h.Add("X", "a")
	h.Add("x", "b=1")
	if v, ok := Field(h, "x"); !ok || v != "a, b=1" {
		t.Fatalf("got %q, %v", v, ok)
	}
	h.Set("y", "")
	if v, ok := Field(h, "y"); !ok || v != "" {
		t.Fatalf("empty field: %q, %v", v, ok)
	}
}

func TestBase(t *testing.T) {
	comps := []sf.Item{{Value: sf.String("authorization")}, {Value: sf.String("atproto-space-audience")}}
	got, err := Base(comps, []string{" Atproto-Space-Credential x ", "did:example:repo"}, `("authorization" "atproto-space-audience");tag="t"`)
	want := "\"authorization\": Atproto-Space-Credential x\n\"atproto-space-audience\": did:example:repo\n\"@signature-params\": (\"authorization\" \"atproto-space-audience\");tag=\"t\""
	if err != nil || string(got) != want {
		t.Fatalf("got %q, %v\nwant %q", got, err, want)
	}
	if _, err := Base(comps, []string{"one"}, ""); err == nil {
		t.Fatal("accepted a missing value")
	}
	if _, err := Base([]sf.Item{{Value: sf.Token("")}}, []string{"v"}, ""); err == nil {
		t.Fatal("accepted an invalid component")
	}
}

func TestFind(t *testing.T) {
	req := Requirements{
		Tag:        "t",
		Components: []sf.Item{{Value: sf.String("a")}},
		Alg:        "hmac-sha256",
		KeyID:      "did:key:z",
	}
	mk := func(input, sig string) http.Header {
		h := http.Header{}
		if input != "-" {
			h.Set("signature-input", input)
		}
		if sig != "-" {
			h.Set("signature", sig)
		}
		return h
	}
	got, err := Find(mk(`s=("a");tag="t";keyid="did:key:z";created=1, o=("b");tag="u"`, `o=:AA==:, s=:AAEC:`), req)
	if err != nil || got.Params != `("a");tag="t";keyid="did:key:z";created=1` || !bytes.Equal(got.Signature, []byte{0, 1, 2}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	rejects := map[string]http.Header{
		"no input":          mk("-", `s=:AAEC:`),
		"no signature":      mk(`s=("a");tag="t"`, "-"),
		"bad input":         mk(`s=(`, `s=:AAEC:`),
		"bad signature":     mk(`s=("a");tag="t"`, `s=(`),
		"no tag":            mk(`s=("a");tag="u"`, `s=:AAEC:`),
		"tag token":         mk(`s=("a");tag=t`, `s=:AAEC:`),
		"two tags":          mk(`s=("a");tag="t", r=("a");tag="t"`, `s=:AAEC:, r=:AAEC:`),
		"signature missing": mk(`s=("a");tag="t"`, `r=:AAEC:`),
		"signature string":  mk(`s=("a");tag="t"`, `s="AAEC"`),
		"signature list":    mk(`s=("a");tag="t"`, `s=(:AAEC:)`),
		"signature params":  mk(`s=("a");tag="t"`, `s=:AAEC:;x`),
		"signature base64":  mk(`s=("a");tag="t"`, `s=:A:`),
		"components":        mk(`s=("a" "b");tag="t"`, `s=:AAEC:`),
		"alg":               mk(`s=("a");tag="t";alg="other"`, `s=:AAEC:`),
		"alg token":         mk(`s=("a");tag="t";alg=hmac-sha256`, `s=:AAEC:`),
		"keyid":             mk(`s=("a");tag="t";keyid="did:key:y"`, `s=:AAEC:`),
	}
	for name, h := range rejects {
		if got, err := Find(h, req); err == nil {
			t.Errorf("%s: found %+v", name, got)
		}
	}
}

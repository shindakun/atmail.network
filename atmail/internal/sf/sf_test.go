package sf

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/shindakun/atmail.network/internal/conformance"
)

type vectorCase struct {
	Kind   string `json:"kind"`
	Input  string `json:"input"`
	Expect struct {
		OK         bool            `json:"ok"`
		Value      json.RawMessage `json:"value"`
		Serialized string          `json:"serialized"`
	} `json:"expect"`
}

func loadVectors(t *testing.T) []vectorCase {
	t.Helper()
	b, err := conformance.Read("spaces/sf.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []vectorCase `json:"cases"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no sf vectors")
	}
	return file.Cases
}

// The JSON shapes below match sfBare, sfParams, and sfMember in
// scripts/space-vectors.mjs.

func bareJSON(b BareItem) map[string]any {
	switch b.Kind() {
	case KindInteger:
		n, _ := b.AsInt()
		return map[string]any{"integer": n}
	case KindDecimal:
		f, _ := b.AsFloat()
		return map[string]any{"decimal": f}
	case KindString:
		s, _ := b.AsString()
		return map[string]any{"string": s}
	case KindToken:
		s, _ := b.AsToken()
		return map[string]any{"token": s}
	case KindByteSequence:
		s, _ := b.AsBase64()
		return map[string]any{"bytes": s}
	case KindBoolean:
		v, _ := b.AsBool()
		return map[string]any{"boolean": v}
	}
	return nil
}

func paramsJSON(p Params) []any {
	out := []any{}
	for _, x := range p {
		out = append(out, []any{x.Key, bareJSON(x.Value)})
	}
	return out
}

func memberJSON(m Member) map[string]any {
	if m.Inner != nil {
		items := []any{}
		for _, it := range m.Inner.Items {
			items = append(items, memberJSON(Member{Item: it}))
		}
		return map[string]any{"innerList": items, "params": paramsJSON(m.Inner.Params)}
	}
	return map[string]any{"item": bareJSON(m.Item.Value), "params": paramsJSON(m.Item.Params)}
}

// normalize round-trips v through JSON so numbers compare as float64.
func normalize(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	d := json.NewDecoder(bytes.NewReader(b))
	if err := d.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func parseKind(kind, input string) (value any, serialized string, err error) {
	switch kind {
	case "dictionary":
		d, err := ParseDictionary(input)
		if err != nil {
			return nil, "", err
		}
		out := []any{}
		for _, m := range d {
			out = append(out, []any{m.Key, memberJSON(m.Member)})
		}
		s, err := d.Serialize()
		return out, s, err
	case "list":
		l, err := ParseList(input)
		if err != nil {
			return nil, "", err
		}
		out := []any{}
		for _, m := range l {
			out = append(out, memberJSON(m))
		}
		s, err := l.Serialize()
		return out, s, err
	case "item":
		it, err := ParseItem(input)
		if err != nil {
			return nil, "", err
		}
		s, err := it.Serialize()
		return memberJSON(Member{Item: it}), s, err
	}
	panic("unknown kind " + kind)
}

func TestVectors(t *testing.T) {
	for _, c := range loadVectors(t) {
		t.Run(c.Kind+"/"+c.Input, func(t *testing.T) {
			value, serialized, err := parseKind(c.Kind, c.Input)
			if !c.Expect.OK {
				if err == nil {
					t.Fatalf("parsed %q, upstream rejects it", c.Input)
				}
				return
			}
			if err != nil {
				t.Fatalf("upstream accepts %q: %v", c.Input, err)
			}
			if serialized != c.Expect.Serialized {
				t.Errorf("serialized %q, upstream %q", serialized, c.Expect.Serialized)
			}
			var want any
			if err := json.Unmarshal(c.Expect.Value, &want); err != nil {
				t.Fatal(err)
			}
			if got := normalize(t, value); !reflect.DeepEqual(got, want) {
				g, _ := json.Marshal(got)
				t.Errorf("value %s, upstream %s", g, c.Expect.Value)
			}
		})
	}
}

// Serialization is a fixed point: parsing the output gives the output again.
func TestReserializeIsStable(t *testing.T) {
	for _, c := range loadVectors(t) {
		if !c.Expect.OK {
			continue
		}
		_, again, err := parseKind(c.Kind, c.Expect.Serialized)
		if err != nil || again != c.Expect.Serialized {
			t.Errorf("%s %q: re-parse gave %q, %v", c.Kind, c.Expect.Serialized, again, err)
		}
	}
}

// The upstream header strings (mac.test.ts, http-signature.test.ts), built
// from values.
func TestUpstreamHeaders(t *testing.T) {
	sfFlag := Params{{Key: "sf", Value: Bool(true)}}
	request := Dictionary{{Key: "mac", Member: Member{Inner: &InnerList{
		Items: []Item{{Value: String("atproto-space-commit"), Params: sfFlag}},
		Params: Params{
			{Key: "keyid", Value: String("did:key:zDnaExample")},
			{Key: "tag", Value: String("atproto-space-commit")},
		},
	}}}}
	commit := Dictionary{
		{Key: "ver", Member: Member{Item: Item{Value: Integer(1)}}},
		{Key: "repo", Member: Member{Item: Item{Value: String("did:example:alice")}}},
		{Key: "space", Member: Member{Item: Item{Value: String("at:space/did:example:space/app.bsky.group/test")}}},
		{Key: "rev", Member: Member{Item: Item{Value: String("3kbcq3p7ad400")}}},
		{Key: "data", Member: Member{Item: Item{Value: Bytes(bytes.Repeat([]byte{1}, 32))}}},
	}
	credential := InnerList{
		Items:  []Item{{Value: String("authorization")}, {Value: String("atproto-space-audience")}},
		Params: Params{{Key: "tag", Value: String("atproto-space-credential")}},
	}
	tests := []struct {
		name string
		got  func() (string, error)
		want string
	}{
		{"commit request", request.Serialize, `mac=("atproto-space-commit";sf);keyid="did:key:zDnaExample";tag="atproto-space-commit"`},
		{"commit header", commit.Serialize, `ver=1, repo="did:example:alice", space="at:space/did:example:space/app.bsky.group/test", rev="3kbcq3p7ad400", data=:AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=:`},
		{"credential signature input", credential.Serialize, `("authorization" "atproto-space-audience");tag="atproto-space-credential"`},
	}
	for _, tt := range tests {
		got, err := tt.got()
		if err != nil || got != tt.want {
			t.Errorf("%s: got %q, %v; want %q", tt.name, got, err, tt.want)
		}
	}
}

func TestDecimalNormalizes(t *testing.T) {
	tests := []struct {
		in   float64
		kind Kind
		want string
	}{
		{2, KindInteger, "2"},
		{math.Copysign(0, -1), KindInteger, "0"},
		{1.5, KindDecimal, "1.5"},
		{-0.125, KindDecimal, "-0.125"},
		{0.1, KindDecimal, "0.1"},
	}
	for _, tt := range tests {
		b := Decimal(tt.in)
		got, err := b.Serialize()
		if b.Kind() != tt.kind || err != nil || got != tt.want {
			t.Errorf("Decimal(%v): kind %d, %q, %v; want kind %d, %q", tt.in, b.Kind(), got, err, tt.kind, tt.want)
		}
	}
}

func TestSerializeRejects(t *testing.T) {
	tests := []struct {
		name string
		fn   func() (string, error)
	}{
		{"integer too large", Integer(1_000_000_000_000_000).Serialize},
		{"integer too small", Integer(-1_000_000_000_000_000).Serialize},
		{"decimal NaN", Decimal(math.NaN()).Serialize},
		{"decimal infinite", Decimal(math.Inf(1)).Serialize},
		{"decimal 13 integer digits", Decimal(1234567890123.5).Serialize},
		{"string control byte", String("a\nb").Serialize},
		{"string non-ASCII", String("café").Serialize},
		{"token empty", Token("").Serialize},
		{"token bad start", Token("1a").Serialize},
		{"token bad char", Token("a b").Serialize},
		{"zero bare item", BareItem{}.Serialize},
		{"key uppercase", Dictionary{{Key: "A", Member: Member{Item: Item{Value: Integer(1)}}}}.Serialize},
		{"key empty", Params{{Key: "", Value: Integer(1)}}.Serialize},
		{"param key bad char", Params{{Key: "a b", Value: Integer(1)}}.Serialize},
		{"bad member value", Dictionary{{Key: "a", Member: Member{Item: Item{Value: String("\x00")}}}}.Serialize},
		{"bad inner list item", InnerList{Items: []Item{{Value: Token("")}}}.Serialize},
		{"bad list member", List{{Item: Item{Value: BareItem{}}}}.Serialize},
	}
	for _, tt := range tests {
		if s, err := tt.fn(); err == nil {
			t.Errorf("%s: serialized %q, want an error", tt.name, s)
		}
	}
}

func TestStringEscapes(t *testing.T) {
	got, err := String(`a"b\c`).Serialize()
	if want := `"a\"b\\c"`; err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
	it, err := ParseItem(got)
	if s, _ := it.Value.AsString(); err != nil || s != `a"b\c` {
		t.Fatalf("round trip gave %q, %v", s, err)
	}
}

func TestAccessors(t *testing.T) {
	d, err := ParseDictionary(`i=7, f=1.5, s="x", t=tok, b=:AAEC:, y=?0, l=(1);p=2`)
	if err != nil {
		t.Fatal(err)
	}
	get := func(k string) BareItem {
		m, ok := d.Get(k)
		if !ok || m.IsInnerList() {
			t.Fatalf("no item %q", k)
		}
		return m.Item.Value
	}
	if n, ok := get("i").AsInt(); !ok || n != 7 {
		t.Errorf("i = %d, %v", n, ok)
	}
	if f, ok := get("i").AsFloat(); !ok || f != 7 {
		t.Errorf("i as float = %v, %v", f, ok)
	}
	if f, ok := get("f").AsFloat(); !ok || f != 1.5 {
		t.Errorf("f = %v, %v", f, ok)
	}
	if _, ok := get("f").AsInt(); ok {
		t.Error("a decimal is not an integer")
	}
	if s, ok := get("s").AsString(); !ok || s != "x" {
		t.Errorf("s = %q, %v", s, ok)
	}
	if _, ok := get("t").AsString(); ok {
		t.Error("a token is not a string")
	}
	if s, ok := get("t").AsToken(); !ok || s != "tok" {
		t.Errorf("t = %q, %v", s, ok)
	}
	if s, ok := get("b").AsBase64(); !ok || s != "AAEC" {
		t.Errorf("b = %q, %v", s, ok)
	}
	if v, ok := get("y").AsBool(); !ok || v {
		t.Errorf("y = %v, %v", v, ok)
	}
	l, ok := d.Get("l")
	if !ok || !l.IsInnerList() {
		t.Fatal("l is not an inner list")
	}
	if p, ok := l.Inner.Params.Get("p"); !ok || bareJSON(p)["integer"] != int64(2) {
		t.Errorf("l;p = %v, %v", p, ok)
	}
	if _, ok := d.Get("missing"); ok {
		t.Error("Get found a missing key")
	}
	if _, ok := l.Inner.Params.Get("missing"); ok {
		t.Error("Params.Get found a missing key")
	}
	if b := Bytes([]byte{0, 1, 2}); bareJSON(b)["bytes"] != "AAEC" {
		t.Errorf("Bytes = %v", bareJSON(b))
	}
}

func TestParseErrorOffset(t *testing.T) {
	_, err := ParseDictionary("a=1, ")
	var pe *ParseError
	if !errors.As(err, &pe) || pe.Offset != 5 || !strings.Contains(pe.Error(), "offset 5") {
		t.Fatalf("got %#v", err)
	}
}

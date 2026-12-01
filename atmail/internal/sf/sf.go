// Package sf parses and serializes HTTP structured fields (RFC 9651).
//
// It follows the structured-headers npm package 1.0.1, which @atproto/space
// uses. A MAC covers a header as that package re-serializes it, so its
// behavior is part of the wire format, including where it departs from the
// RFC:
//
//   - A byte sequence keeps its base64 text as written. Any text over
//     [A-Za-z0-9+/=] parses, and serialization writes the text back unchanged.
//   - Numbers are JavaScript numbers. A decimal with an integral value is an
//     integer: "1.0" parses as Integer 1 and serializes as "1".
//   - Dates and display strings are not supported.
//   - A repeated key takes the last value and keeps the position of the first.
//
// conformance/fixtures/spaces/sf.json holds the package's results for
// reference inputs.
package sf

import (
	"encoding/base64"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Kind is the type of a bare item.
type Kind uint8

// The bare item types.
const (
	KindInteger Kind = iota + 1
	KindDecimal
	KindString
	KindToken
	KindByteSequence
	KindBoolean
)

// Integer limits (RFC 9651 §3.3.1).
const (
	maxInteger = 999_999_999_999_999
	minInteger = -maxInteger
)

// BareItem is an Integer, Decimal, String, Token, Byte Sequence, or Boolean.
// The zero value is invalid.
type BareItem struct {
	kind Kind
	num  float64 // Integer and Decimal.
	str  string  // String, Token, and the base64 text of a Byte Sequence.
	b    bool
}

// Integer returns an Integer item.
func Integer(n int64) BareItem { return BareItem{kind: KindInteger, num: float64(n)} }

// Decimal returns a Decimal item. An integral value gives an Integer.
func Decimal(f float64) BareItem {
	if f == math.Trunc(f) && !math.IsInf(f, 0) {
		return BareItem{kind: KindInteger, num: f + 0} // + 0 turns -0 into 0.
	}
	return BareItem{kind: KindDecimal, num: f}
}

// String returns a String item.
func String(s string) BareItem { return BareItem{kind: KindString, str: s} }

// Token returns a Token item.
func Token(s string) BareItem { return BareItem{kind: KindToken, str: s} }

// Bytes returns a Byte Sequence item with padded base64 text.
func Bytes(b []byte) BareItem {
	return BareItem{kind: KindByteSequence, str: base64.StdEncoding.EncodeToString(b)}
}

// Bool returns a Boolean item.
func Bool(v bool) BareItem { return BareItem{kind: KindBoolean, b: v} }

// Kind returns the type of the item.
func (b BareItem) Kind() Kind { return b.kind }

// AsInt returns the value of an Integer.
func (b BareItem) AsInt() (int64, bool) {
	return int64(b.num), b.kind == KindInteger
}

// AsFloat returns the value of an Integer or a Decimal.
func (b BareItem) AsFloat() (float64, bool) {
	return b.num, b.kind == KindInteger || b.kind == KindDecimal
}

// AsString returns the value of a String.
func (b BareItem) AsString() (string, bool) { return b.str, b.kind == KindString }

// AsToken returns the value of a Token.
func (b BareItem) AsToken() (string, bool) { return b.str, b.kind == KindToken }

// AsBase64 returns the base64 text of a Byte Sequence, as written.
func (b BareItem) AsBase64() (string, bool) { return b.str, b.kind == KindByteSequence }

// AsBool returns the value of a Boolean.
func (b BareItem) AsBool() (bool, bool) { return b.b, b.kind == KindBoolean }

// isTrue reports whether b is the Boolean true, which parameters and
// dictionary members write as a bare key.
func (b BareItem) isTrue() bool { return b.kind == KindBoolean && b.b }

// Param is one parameter.
type Param struct {
	Key   string
	Value BareItem
}

// Params is an ordered set of parameters.
type Params []Param

// Get returns the value of the parameter key.
func (p Params) Get(key string) (BareItem, bool) {
	for _, x := range p {
		if x.Key == key {
			return x.Value, true
		}
	}
	return BareItem{}, false
}

// Item is a bare item with parameters.
type Item struct {
	Value  BareItem
	Params Params
}

// InnerList is a list of items with parameters.
type InnerList struct {
	Items  []Item
	Params Params
}

// Member is a List or Dictionary member: an Item, or an InnerList when Inner
// is set.
type Member struct {
	Item  Item
	Inner *InnerList
}

// IsInnerList reports whether m is an inner list.
func (m Member) IsInnerList() bool { return m.Inner != nil }

// DictMember is a keyed Dictionary member.
type DictMember struct {
	Key string
	Member
}

// Dictionary is an ordered map of members.
type Dictionary []DictMember

// Get returns the member under key.
func (d Dictionary) Get(key string) (Member, bool) {
	for _, m := range d {
		if m.Key == key {
			return m.Member, true
		}
	}
	return Member{}, false
}

// List is a list of members.
type List []Member

// ---- Serialization ----

// Serialize returns the field value of d.
func (d Dictionary) Serialize() (string, error) {
	parts := make([]string, 0, len(d))
	for _, m := range d {
		if err := checkKey(m.Key); err != nil {
			return "", err
		}
		var s string
		var err error
		if m.Inner == nil && m.Item.Value.isTrue() {
			s, err = m.Item.Params.Serialize()
		} else {
			s, err = m.serialize()
			s = "=" + s
		}
		if err != nil {
			return "", err
		}
		parts = append(parts, m.Key+s)
	}
	return strings.Join(parts, ", "), nil
}

// Serialize returns the field value of l.
func (l List) Serialize() (string, error) {
	parts := make([]string, 0, len(l))
	for _, m := range l {
		s, err := m.serialize()
		if err != nil {
			return "", err
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, ", "), nil
}

func (m Member) serialize() (string, error) {
	if m.Inner != nil {
		return m.Inner.Serialize()
	}
	return m.Item.Serialize()
}

// Serialize returns the serialized inner list, e.g. ("a" "b");p=1.
func (il InnerList) Serialize() (string, error) {
	parts := make([]string, 0, len(il.Items))
	for _, it := range il.Items {
		s, err := it.Serialize()
		if err != nil {
			return "", err
		}
		parts = append(parts, s)
	}
	p, err := il.Params.Serialize()
	if err != nil {
		return "", err
	}
	return "(" + strings.Join(parts, " ") + ")" + p, nil
}

// Serialize returns the serialized item.
func (it Item) Serialize() (string, error) {
	v, err := it.Value.Serialize()
	if err != nil {
		return "", err
	}
	p, err := it.Params.Serialize()
	if err != nil {
		return "", err
	}
	return v + p, nil
}

// Serialize returns the serialized parameters, each with its leading ";".
func (p Params) Serialize() (string, error) {
	var sb strings.Builder
	for _, x := range p {
		if err := checkKey(x.Key); err != nil {
			return "", err
		}
		sb.WriteString(";" + x.Key)
		if x.Value.isTrue() {
			continue
		}
		v, err := x.Value.Serialize()
		if err != nil {
			return "", err
		}
		sb.WriteString("=" + v)
	}
	return sb.String(), nil
}

// Serialize returns the serialized bare item.
func (b BareItem) Serialize() (string, error) {
	switch b.kind {
	case KindInteger:
		if b.num < minInteger || b.num > maxInteger {
			return "", fmt.Errorf("sf: integer %v out of range", b.num)
		}
		return strconv.FormatInt(int64(b.num), 10), nil
	case KindDecimal:
		if math.IsNaN(b.num) || math.IsInf(b.num, 0) {
			return "", fmt.Errorf("sf: decimal %v is not finite", b.num)
		}
		// toFixed(3) with trailing zeros removed, as the npm package does.
		s := strings.TrimRight(strconv.FormatFloat(b.num, 'f', 3, 64), "0")
		if whole, _, _ := strings.Cut(strings.TrimPrefix(s, "-"), "."); len(whole) > 12 {
			return "", fmt.Errorf("sf: decimal %v has more than 12 integer digits", b.num)
		}
		return s, nil
	case KindString:
		for i := 0; i < len(b.str); i++ {
			if b.str[i] < 0x20 || b.str[i] > 0x7e {
				return "", fmt.Errorf("sf: string %q is not printable ASCII", b.str)
			}
		}
		r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
		return `"` + r.Replace(b.str) + `"`, nil
	case KindToken:
		if !isToken(b.str) {
			return "", fmt.Errorf("sf: invalid token %q", b.str)
		}
		return b.str, nil
	case KindByteSequence:
		for i := 0; i < len(b.str); i++ {
			if !isBase64Char(b.str[i]) {
				return "", fmt.Errorf("sf: invalid base64 text %q", b.str)
			}
		}
		return ":" + b.str + ":", nil
	case KindBoolean:
		if b.b {
			return "?1", nil
		}
		return "?0", nil
	}
	return "", fmt.Errorf("sf: invalid bare item")
}

func checkKey(k string) error {
	if k == "" || !isKeyStart(k[0]) {
		return fmt.Errorf("sf: invalid key %q", k)
	}
	for i := 1; i < len(k); i++ {
		if !isKeyChar(k[i]) {
			return fmt.Errorf("sf: invalid key %q", k)
		}
	}
	return nil
}

func isToken(s string) bool {
	if s == "" || !isTokenStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isTokenChar(s[i]) {
			return false
		}
	}
	return true
}

// ---- Parsing ----

// ParseError reports malformed input and the byte offset where parsing stopped.
type ParseError struct {
	Offset int
	Msg    string
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("sf: %s at offset %d", e.Msg, e.Offset)
}

// ParseDictionary parses a Dictionary field value.
func ParseDictionary(s string) (Dictionary, error) {
	p := parser{in: s}
	return catch(p.dictionary)
}

// ParseList parses a List field value.
func ParseList(s string) (List, error) {
	p := parser{in: s}
	return catch(p.list)
}

// ParseItem parses an Item field value.
func ParseItem(s string) (Item, error) {
	p := parser{in: s}
	return catch(func() Item {
		p.skipSP()
		it := p.item()
		p.skipSP()
		if !p.eof() {
			p.fail("unexpected characters at end of input")
		}
		return it
	})
}

// The parser reports errors by panicking with a *ParseError, which catch
// turns into a return value.
type parser struct {
	in  string
	pos int
}

func catch[T any](fn func() T) (v T, err error) {
	defer func() {
		if r := recover(); r != nil {
			pe, ok := r.(*ParseError)
			if !ok {
				panic(r)
			}
			var zero T
			v, err = zero, pe
		}
	}()
	return fn(), nil
}

func (p *parser) fail(msg string) { panic(&ParseError{Offset: p.pos, Msg: msg}) }

func (p *parser) eof() bool { return p.pos >= len(p.in) }

// peek returns the next byte, or 0 at the end of input. No valid input
// contains a NUL byte, so 0 never matches a character the parser expects.
func (p *parser) peek() byte {
	if p.eof() {
		return 0
	}
	return p.in[p.pos]
}

func (p *parser) skipSP() {
	for p.peek() == ' ' {
		p.pos++
	}
}

func (p *parser) skipOWS() {
	for c := p.peek(); c == ' ' || c == '\t'; c = p.peek() {
		p.pos++
	}
}

func (p *parser) expect(c byte) {
	if p.peek() != c {
		p.fail(fmt.Sprintf("expected %q", c))
	}
	p.pos++
}

func (p *parser) dictionary() Dictionary {
	d := Dictionary{}
	p.skipSP()
	for !p.eof() {
		key := p.key()
		var m Member
		if p.peek() == '=' {
			p.pos++
			m = p.member()
		} else {
			m = Member{Item: Item{Value: Bool(true), Params: p.params()}}
		}
		replaced := false
		for i := range d {
			if d[i].Key == key {
				d[i].Member = m
				replaced = true
				break
			}
		}
		if !replaced {
			d = append(d, DictMember{Key: key, Member: m})
		}
		p.skipOWS()
		if p.eof() {
			return d
		}
		p.expect(',')
		p.skipOWS()
		if p.eof() {
			p.fail("trailing comma")
		}
	}
	return d
}

func (p *parser) list() List {
	l := List{}
	p.skipSP()
	for !p.eof() {
		l = append(l, p.member())
		p.skipOWS()
		if p.eof() {
			return l
		}
		p.expect(',')
		p.skipOWS()
		if p.eof() {
			p.fail("trailing comma")
		}
	}
	return l
}

func (p *parser) member() Member {
	if p.peek() == '(' {
		il := p.innerList()
		return Member{Inner: &il}
	}
	return Member{Item: p.item()}
}

func (p *parser) innerList() InnerList {
	p.expect('(')
	items := []Item{}
	for !p.eof() {
		p.skipSP()
		if p.peek() == ')' {
			p.pos++
			return InnerList{Items: items, Params: p.params()}
		}
		items = append(items, p.item())
		if c := p.peek(); c != ' ' && c != ')' {
			p.fail("expected a space or ) after an inner list item")
		}
	}
	p.fail("unterminated inner list")
	return InnerList{}
}

func (p *parser) item() Item {
	v := p.bareItem()
	return Item{Value: v, Params: p.params()}
}

func (p *parser) params() Params {
	var ps Params
	for p.peek() == ';' {
		p.pos++
		p.skipSP()
		key := p.key()
		v := Bool(true)
		if p.peek() == '=' {
			p.pos++
			v = p.bareItem()
		}
		replaced := false
		for i := range ps {
			if ps[i].Key == key {
				ps[i].Value = v
				replaced = true
				break
			}
		}
		if !replaced {
			ps = append(ps, Param{Key: key, Value: v})
		}
	}
	return ps
}

func (p *parser) bareItem() BareItem {
	c := p.peek()
	switch {
	case p.eof():
		p.fail("unexpected end of input")
	case c == '-' || isDigit(c):
		return p.number()
	case c == '"':
		return p.string()
	case isTokenStart(c):
		return p.token()
	case c == ':':
		return p.byteSequence()
	case c == '?':
		return p.boolean()
	}
	p.fail("unexpected input")
	return BareItem{}
}

func (p *parser) number() BareItem {
	neg := false
	if p.peek() == '-' {
		neg = true
		p.pos++
	}
	if !isDigit(p.peek()) {
		p.fail("expected a digit")
	}
	decimal := false
	var num strings.Builder
	for !p.eof() {
		c := p.in[p.pos]
		p.pos++
		switch {
		case isDigit(c):
			num.WriteByte(c)
		case !decimal && c == '.':
			if num.Len() > 12 {
				p.fail("decimal has more than 12 integer digits")
			}
			num.WriteByte('.')
			decimal = true
		default:
			p.pos--
			goto done
		}
		if !decimal && num.Len() > 15 {
			p.fail("integer has more than 15 digits")
		}
		if decimal && num.Len() > 16 {
			p.fail("decimal has more than 16 characters")
		}
	}
done:
	s := num.String()
	if !decimal {
		n, _ := strconv.ParseInt(s, 10, 64)
		if neg {
			n = -n
		}
		return Integer(n)
	}
	whole, frac, _ := strings.Cut(s, ".")
	if frac == "" {
		p.fail("decimal ends with a period")
	}
	if len(frac) > 3 {
		p.fail("decimal has more than 3 fraction digits")
	}
	f, _ := strconv.ParseFloat(whole+"."+frac, 64)
	if neg {
		f = -f
	}
	return Decimal(f)
}

func (p *parser) string() BareItem {
	p.expect('"')
	var sb strings.Builder
	for !p.eof() {
		c := p.in[p.pos]
		p.pos++
		switch {
		case c == '\\':
			if p.eof() {
				p.fail("unexpected end of input")
			}
			next := p.in[p.pos]
			p.pos++
			if next != '\\' && next != '"' {
				p.fail(`a backslash must precede \ or "`)
			}
			sb.WriteByte(next)
		case c == '"':
			return String(sb.String())
		case c < 0x20 || c > 0x7e:
			p.fail("string is not printable ASCII")
		default:
			sb.WriteByte(c)
		}
	}
	p.fail("unterminated string")
	return BareItem{}
}

func (p *parser) token() BareItem {
	start := p.pos
	p.pos++
	for !p.eof() && isTokenChar(p.in[p.pos]) {
		p.pos++
	}
	return Token(p.in[start:p.pos])
}

func (p *parser) byteSequence() BareItem {
	p.expect(':')
	end := strings.IndexByte(p.in[p.pos:], ':')
	if end < 0 {
		p.fail(`no closing ":" for byte sequence`)
	}
	text := p.in[p.pos : p.pos+end]
	p.pos += end + 1
	for i := 0; i < len(text); i++ {
		if !isBase64Char(text[i]) {
			p.fail("byte sequence is not base64")
		}
	}
	return BareItem{kind: KindByteSequence, str: text}
}

func (p *parser) boolean() BareItem {
	p.expect('?')
	c := p.peek()
	p.pos++
	switch c {
	case '1':
		return Bool(true)
	case '0':
		return Bool(false)
	}
	p.fail(`expected "1" or "0"`)
	return BareItem{}
}

func (p *parser) key() string {
	if !isKeyStart(p.peek()) {
		p.fail("a key must begin with a-z or *")
	}
	start := p.pos
	for !p.eof() && isKeyChar(p.in[p.pos]) {
		p.pos++
	}
	return p.in[start:p.pos]
}

// ---- Character classes ----

func isDigit(c byte) bool      { return c >= '0' && c <= '9' }
func isLower(c byte) bool      { return c >= 'a' && c <= 'z' }
func isAlpha(c byte) bool      { return isLower(c) || (c >= 'A' && c <= 'Z') }
func isKeyStart(c byte) bool   { return isLower(c) || c == '*' }
func isKeyChar(c byte) bool    { return isKeyStart(c) || isDigit(c) || strings.IndexByte("_-.", c) >= 0 }
func isTokenStart(c byte) bool { return isAlpha(c) || c == '*' }
func isTokenChar(c byte) bool {
	return isAlpha(c) || isDigit(c) || strings.IndexByte(":/!#$%&'*+-.^_`|~", c) >= 0
}

func isBase64Char(c byte) bool {
	return isAlpha(c) || isDigit(c) || c == '+' || c == '/' || c == '='
}

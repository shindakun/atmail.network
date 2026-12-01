// Package lexcbor checks whether bytes decode as @atproto/lex-cbor decode
// accepts them: cborg in strict mode with the atproto options.
//
// A repo host hashes the raw bytes of a record, so a reader must accept what
// upstream accepts and reject what it rejects, not what a canonical encoder
// would write. Upstream accepts:
//
//   - map keys in any order, and floats in any width, including non-minimal
//     ones;
//   - undefined, read as null;
//   - integers to 64 bits;
//   - text that is not valid UTF-8, decoded with replacement characters.
//
// It rejects:
//
//   - integers, lengths, and tag numbers in a longer form than needed;
//   - indefinite lengths;
//   - map keys that are not text, and repeated keys;
//   - NaN and infinities;
//   - simple values other than false, true, null, and undefined;
//   - tags other than 42, and a tag 42 that is not a 0x00-prefixed CID;
//   - bytes after the first item.
//
// conformance/fixtures/spaces/star.json holds upstream's result for each.
package lexcbor

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/ipfs/go-cid"
)

// maxDepth bounds nesting, so a hostile record cannot exhaust the stack.
const maxDepth = 512

// Kind is the type of the top-level item.
type Kind int

// The top-level kinds that matter to callers.
const (
	KindOther Kind = iota
	KindMap
)

// Check reports whether b is one item upstream decodes, and the kind of that
// item.
func Check(b []byte) (Kind, error) {
	c := checker{b: b}
	major, err := c.item(0)
	if err != nil {
		return KindOther, err
	}
	if c.pos != len(b) {
		return KindOther, fmt.Errorf("lexcbor: %d bytes after the item", len(b)-c.pos)
	}
	if major == 5 {
		return KindMap, nil
	}
	return KindOther, nil
}

type checker struct {
	b   []byte
	pos int
}

var errEOF = errors.New("lexcbor: unexpected end of data")

func (c *checker) take(n int) ([]byte, error) {
	if n < 0 || len(c.b)-c.pos < n {
		return nil, errEOF
	}
	out := c.b[c.pos : c.pos+n]
	c.pos += n
	return out, nil
}

// head reads an item head and returns its major type, additional info, and
// argument. It rejects arguments in a longer form than needed.
func (c *checker) head() (major, info byte, arg uint64, err error) {
	first, err := c.take(1)
	if err != nil {
		return 0, 0, 0, err
	}
	major, info = first[0]>>5, first[0]&0x1f
	if major == 7 {
		// Floats and simple values carry no length argument.
		return major, info, 0, nil
	}
	switch {
	case info < 24:
		return major, info, uint64(info), nil
	case info == 31:
		return 0, 0, 0, errors.New("lexcbor: indefinite length")
	case info > 27:
		return 0, 0, 0, fmt.Errorf("lexcbor: reserved additional info %d", info)
	}
	size := 1 << (info - 24)
	raw, err := c.take(size)
	if err != nil {
		return 0, 0, 0, err
	}
	var minimum uint64
	switch size {
	case 1:
		arg, minimum = uint64(raw[0]), 24
	case 2:
		arg, minimum = uint64(binary.BigEndian.Uint16(raw)), 1<<8
	case 4:
		arg, minimum = uint64(binary.BigEndian.Uint32(raw)), 1<<16
	case 8:
		arg, minimum = binary.BigEndian.Uint64(raw), 1<<32
	}
	if arg < minimum {
		return 0, 0, 0, errors.New("lexcbor: integer encoded in more bytes than needed")
	}
	return major, info, arg, nil
}

// item checks one item and returns its major type.
func (c *checker) item(depth int) (byte, error) {
	if depth > maxDepth {
		return 0, errors.New("lexcbor: nested too deeply")
	}
	major, info, arg, err := c.head()
	if err != nil {
		return 0, err
	}
	switch major {
	case 0, 1:
		return major, nil
	case 2, 3:
		if arg > uint64(len(c.b)-c.pos) {
			return 0, errEOF
		}
		_, err := c.take(int(arg))
		return major, err
	case 4:
		for i := uint64(0); i < arg; i++ {
			if _, err := c.item(depth + 1); err != nil {
				return 0, err
			}
		}
		return major, nil
	case 5:
		seen := make(map[string]bool, min(arg, 1024))
		for i := uint64(0); i < arg; i++ {
			kmajor, _, klen, err := c.head()
			if err != nil {
				return 0, err
			}
			if kmajor != 3 {
				return 0, errors.New("lexcbor: map key is not text")
			}
			if klen > uint64(len(c.b)-c.pos) {
				return 0, errEOF
			}
			key, _ := c.take(int(klen))
			if seen[string(key)] {
				return 0, fmt.Errorf("lexcbor: repeated map key %q", key)
			}
			seen[string(key)] = true
			if _, err := c.item(depth + 1); err != nil {
				return 0, err
			}
		}
		return major, nil
	case 6:
		if arg != 42 {
			return 0, fmt.Errorf("lexcbor: unsupported tag %d", arg)
		}
		return major, c.cid()
	}
	return major, c.simple(info)
}

// cid checks the content of tag 42: a byte string of 0x00 and a binary CID.
func (c *checker) cid() error {
	major, _, n, err := c.head()
	if err != nil {
		return err
	}
	if major != 2 {
		return errors.New("lexcbor: tag 42 does not hold bytes")
	}
	if n > uint64(len(c.b)-c.pos) {
		return errEOF
	}
	b, _ := c.take(int(n))
	if len(b) == 0 || b[0] != 0 {
		return errors.New("lexcbor: CID without the 0x00 prefix")
	}
	if _, err := cid.Cast(b[1:]); err != nil {
		return fmt.Errorf("lexcbor: invalid CID: %w", err)
	}
	return nil
}

// simple checks a major type 7 item: false, true, null, undefined, or a
// finite float.
func (c *checker) simple(info byte) error {
	var f float64
	switch info {
	case 20, 21, 22, 23:
		return nil
	case 25:
		raw, err := c.take(2)
		if err != nil {
			return err
		}
		f = halfToFloat(binary.BigEndian.Uint16(raw))
	case 26:
		raw, err := c.take(4)
		if err != nil {
			return err
		}
		f = float64(math.Float32frombits(binary.BigEndian.Uint32(raw)))
	case 27:
		raw, err := c.take(8)
		if err != nil {
			return err
		}
		f = math.Float64frombits(binary.BigEndian.Uint64(raw))
	case 31:
		return errors.New("lexcbor: unexpected break")
	default:
		return fmt.Errorf("lexcbor: unsupported simple value %d", info)
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return errors.New("lexcbor: NaN or infinity")
	}
	return nil
}

func halfToFloat(h uint16) float64 {
	exp := (h >> 10) & 0x1f
	frac := float64(h & 0x3ff)
	var v float64
	switch exp {
	case 0:
		v = frac * math.Pow(2, -24)
	case 31:
		if frac == 0 {
			v = math.Inf(1)
		} else {
			v = math.NaN()
		}
	default:
		v = (1 + frac/1024) * math.Pow(2, float64(exp)-15)
	}
	if h&0x8000 != 0 {
		v = -v
	}
	return v
}

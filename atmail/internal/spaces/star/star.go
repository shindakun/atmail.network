// Package star reads STAR archives strictly, as @atproto/star readStar does.
//
// An archive is the magic bytes, a length-prefixed metadata map, then
// key/value pairs each after a 0x01 control byte, then a 0x00 control byte:
//
//	[ 2a 6c 01 00 | len | meta ] [ 01 | len | key | len | value ] ... [ 00 ]
//
// Each len is an unsigned LEB128 varint in its shortest form, at most 9 bytes.
// The metadata must be canonical DRISL with a string $type. Lengths are checked
// against the limits before a frame is read, so an oversized frame is never
// buffered. Nothing may follow the end byte.
//
// indigo dasl/star does not reject non-minimal varints or non-canonical
// metadata, which upstream does.
package star

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/bluesky-social/indigo/atproto/atdata"

	"github.com/shindakun/atmail.network/atmail/internal/spaces/lexcbor"
)

// Magic starts every archive.
var Magic = []byte{0x2a, 0x6c, 0x01, 0x00}

const (
	controlEnd     = 0x00
	controlPair    = 0x01
	maxVarintBytes = 9
)

// Limits bound frame lengths. Zero means no limit.
type Limits struct {
	Meta, Key, Value uint64
}

// RepoLimits are the limits of a Spaces repo archive.
var RepoLimits = Limits{Meta: 64 << 10, Key: 4 << 10, Value: 1 << 20}

// ErrParse wraps every archive format failure.
var ErrParse = errors.New("star")

func fail(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrParse, fmt.Sprintf(format, args...))
}

// Reader reads an archive's pairs in order.
type Reader struct {
	r      *bufio.Reader
	limits Limits
	// Meta is the decoded metadata.
	Meta map[string]any
	// MetaBytes is the metadata as it appeared in the archive.
	MetaBytes []byte
	err       error
}

// NewReader reads the magic bytes and the metadata.
func NewReader(r io.Reader, limits Limits) (*Reader, error) {
	sr := &Reader{r: bufio.NewReader(r), limits: limits}
	magic := make([]byte, len(Magic))
	if _, err := io.ReadFull(sr.r, magic); err != nil || !bytes.Equal(magic, Magic) {
		return nil, fail("invalid magic bytes")
	}
	metaBytes, err := sr.frame(limits.Meta)
	if err != nil {
		return nil, err
	}
	meta, err := parseMeta(metaBytes)
	if err != nil {
		return nil, err
	}
	sr.Meta, sr.MetaBytes = meta, metaBytes
	return sr, nil
}

// Next returns the next pair. It returns io.EOF after the end byte, once it
// has checked that nothing follows.
func (sr *Reader) Next() (key, value []byte, err error) {
	if sr.err != nil {
		return nil, nil, sr.err
	}
	key, value, err = sr.next()
	if err != nil {
		sr.err = err
	}
	return key, value, err
}

func (sr *Reader) next() (key, value []byte, err error) {
	control, err := sr.byte()
	if err != nil {
		return nil, nil, err
	}
	switch control {
	case controlEnd:
		if _, err := sr.r.ReadByte(); err == nil {
			return nil, nil, fail("unexpected bytes after end of archive")
		} else if !errors.Is(err, io.EOF) {
			return nil, nil, err
		}
		return nil, nil, io.EOF
	case controlPair:
	default:
		return nil, nil, fail("invalid control byte: %d", control)
	}
	if key, err = sr.frame(sr.limits.Key); err != nil {
		return nil, nil, err
	}
	if value, err = sr.frame(sr.limits.Value); err != nil {
		return nil, nil, err
	}
	return key, value, nil
}

func (sr *Reader) byte() (byte, error) {
	b, err := sr.r.ReadByte()
	if errors.Is(err, io.EOF) {
		return 0, fail("unexpected end of archive")
	}
	return b, err
}

// frame reads a length and that many bytes, checking the limit first.
func (sr *Reader) frame(limit uint64) ([]byte, error) {
	n, err := sr.varint()
	if err != nil {
		return nil, err
	}
	if limit > 0 && n > limit {
		return nil, fail("length %d exceeds limit of %d", n, limit)
	}
	// Read in steps, so a false length on a short archive allocates only what
	// arrives.
	var buf bytes.Buffer
	if _, err := io.CopyN(&buf, sr.r, int64(n)); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fail("unexpected end of archive")
		}
		return nil, err
	}
	return buf.Bytes(), nil
}

// varint reads an unsigned LEB128 varint in its shortest form.
func (sr *Reader) varint() (uint64, error) {
	var v uint64
	for i := 0; i < maxVarintBytes; i++ {
		b, err := sr.byte()
		if err != nil {
			return 0, err
		}
		v |= uint64(b&0x7f) << (7 * i)
		if b < 0x80 {
			// A final zero byte only pads the encoding.
			if b == 0 && i > 0 {
				return 0, fail("non-canonical varint")
			}
			return v, nil
		}
	}
	return 0, fail("varint too long")
}

// parseMeta decodes the metadata and checks that it is a map with a string
// $type that re-encodes to the same bytes.
func parseMeta(b []byte) (map[string]any, error) {
	kind, err := lexcbor.Check(b)
	if err != nil {
		return nil, fail("invalid metadata: %v", err)
	}
	if kind != lexcbor.KindMap {
		return nil, fail("metadata must be a map with a $type")
	}
	meta, err := atdata.UnmarshalCBOR(b)
	if err != nil {
		// Upstream decodes some forms atdata rejects, but none of them
		// re-encode to the same bytes, so the result is the same.
		return nil, fail("invalid metadata: %v", err)
	}
	if _, ok := meta["$type"].(string); !ok {
		return nil, fail("metadata must be a map with a $type")
	}
	again, err := atdata.MarshalCBOR(meta)
	if err != nil || !bytes.Equal(again, b) {
		return nil, fail("metadata is not canonical DRISL")
	}
	return meta, nil
}

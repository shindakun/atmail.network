package star

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atdata"
)

func varint(n uint64) []byte {
	var out []byte
	for n >= 0x80 {
		out = append(out, byte(n)|0x80)
		n >>= 7
	}
	return append(out, byte(n))
}

func archive(t *testing.T, pairs ...[2][]byte) []byte {
	t.Helper()
	meta, err := atdata.MarshalCBOR(map[string]any{"$type": "test"})
	if err != nil {
		t.Fatal(err)
	}
	b := append(append(append([]byte{}, Magic...), varint(uint64(len(meta)))...), meta...)
	for _, p := range pairs {
		b = append(b, controlPair)
		b = append(append(b, varint(uint64(len(p[0])))...), p[0]...)
		b = append(append(b, varint(uint64(len(p[1])))...), p[1]...)
	}
	return append(b, controlEnd)
}

func TestRead(t *testing.T) {
	big := bytes.Repeat([]byte{7}, 300) // A two-byte varint length.
	r, err := NewReader(bytes.NewReader(archive(t, [2][]byte{[]byte("a"), big}, [2][]byte{[]byte("b"), nil})), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Meta["$type"] != "test" || len(r.MetaBytes) == 0 {
		t.Fatalf("meta %v", r.Meta)
	}
	k, v, err := r.Next()
	if err != nil || string(k) != "a" || !bytes.Equal(v, big) {
		t.Fatalf("pair 1: %q, %d bytes, %v", k, len(v), err)
	}
	k, v, err = r.Next()
	if err != nil || string(k) != "b" || len(v) != 0 {
		t.Fatalf("pair 2: %q, %q, %v", k, v, err)
	}
	if _, _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("end: %v", err)
	}
	if _, _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("after end: %v", err)
	}
}

func TestErrors(t *testing.T) {
	good := archive(t, [2][]byte{[]byte("a"), []byte("v")})
	if _, err := NewReader(bytes.NewReader(good[:2]), Limits{}); !errors.Is(err, ErrParse) {
		t.Errorf("short magic: %v", err)
	}
	if _, err := NewReader(bytes.NewReader(Magic), Limits{}); !errors.Is(err, ErrParse) {
		t.Errorf("no meta: %v", err)
	}
	if _, err := NewReader(bytes.NewReader(good), Limits{Meta: 1}); !errors.Is(err, ErrParse) {
		t.Errorf("meta limit: %v", err)
	}
	r, err := NewReader(bytes.NewReader(good), Limits{Key: 1, Value: 0})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Next(); err != nil {
		t.Fatalf("key at limit: %v", err)
	}
	// A truncated archive fails and keeps failing.
	r, err = NewReader(bytes.NewReader(good[:len(good)-2]), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err1 := r.Next()
	_, _, err2 := r.Next()
	if !errors.Is(err1, ErrParse) || !errors.Is(err2, err1) {
		t.Fatalf("truncated: %v, then %v", err1, err2)
	}
	// Ten continuation bytes are one too many.
	long := append(append([]byte{}, Magic...), bytes.Repeat([]byte{0x80}, 9)...)
	if _, err := NewReader(bytes.NewReader(append(long, 0x01)), Limits{}); !errors.Is(err, ErrParse) {
		t.Errorf("long varint: %v", err)
	}
	// Metadata must be a map with a string $type.
	for _, meta := range [][]byte{{0x01}, {0xa0}, {0xa1, 0x65, '$', 't', 'y', 'p', 'e', 0x01}} {
		b := append(append(append([]byte{}, Magic...), varint(uint64(len(meta)))...), meta...)
		if _, err := NewReader(bytes.NewReader(append(b, controlEnd)), Limits{}); !errors.Is(err, ErrParse) {
			t.Errorf("meta %x: %v", meta, err)
		}
	}
}

type failingReader struct{ n int }

var errIO = errors.New("io failure")

func (f *failingReader) Read(p []byte) (int, error) {
	if f.n == 0 {
		return 0, errIO
	}
	n := min(f.n, len(p))
	for i := range n {
		p[i] = Magic[i%len(Magic)]
	}
	f.n -= n
	return n, nil
}

// An I/O error is returned as is, not as a format error.
func TestIOError(t *testing.T) {
	if _, err := NewReader(&failingReader{n: 4}, Limits{}); !errors.Is(err, errIO) {
		t.Fatalf("got %v", err)
	}
}

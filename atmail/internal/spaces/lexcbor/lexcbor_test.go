package lexcbor

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// conformance/fixtures/spaces/star.json covers upstream's verdicts through
// repo archives; these cover the remaining branches.
func TestCheck(t *testing.T) {
	cid := "d82a 5825 00 01711220 " + strings.Repeat("ab", 32)
	ok := map[string]Kind{
		"a0":                          KindMap,
		"01":                          KindOther,
		"20":                          KindOther,
		"17":                          KindOther,
		"1818":                        KindOther,
		"190100":                      KindOther,
		"1a00010000":                  KindOther,
		"1b0000000100000000":          KindOther,
		"40":                          KindOther,
		"6161":                        KindOther,
		"80":                          KindOther,
		"f4":                          KindOther,
		"f5":                          KindOther,
		"fa3fc00000":                  KindOther,
		"f98000":                      KindOther, // Negative zero.
		"f90001":                      KindOther, // Subnormal half.
		"a1 6161 " + cid:              KindMap,
		"a1 6161 82 a0 80":            KindMap,
		"a2 6162 01 6161 02":          KindMap,
		"a1 6161 3b ffffffffffffffff": KindMap,
		"a1 60 01":                    KindMap, // Empty key.
		"a2 6161 01 62 6161 02":       KindMap,
		"a1 6161 fb 7fefffffffffffff": KindMap,
	}
	bad := []string{
		"", "18", "1817", "1900ff", "1a0000ffff", "1b00000000ffffffff", "1c", "5f", "7f6161ff", "9f01ff",
		"bf6161 01 ff", "a1 01 02", "a1 6161", "a2 6161 01 6161 02", "c1 00", "d8 2a 01", "d82a 40",
		"d82a 4100", "d82a 5821 01" + strings.Repeat("ab", 32), "d82a 4501020304", "d8 01 00",
		"f0", "f8 20", "ff", "f97c00", "f9fc00", "fa7f800000", "fb7ff8000000000000", "f9",
		"a1 6161 5f", "a1 6161 c1 00", "a1 6161 d82a 4100", "a1 6161 f8 20", "62 61", "4261",
		"0100", "a1 6161 1801", "c2 4101",
	}
	for in, want := range ok {
		got, err := Check(mustHex(t, in))
		if err != nil || got != want {
			t.Errorf("%s: kind %d, %v; want kind %d", in, got, err, want)
		}
	}
	for _, in := range bad {
		if _, err := Check(mustHex(t, in)); err == nil {
			t.Errorf("%s: accepted", in)
		}
	}
}

func TestDepth(t *testing.T) {
	deep := append(bytes.Repeat([]byte{0x81}, maxDepth), 0x01)
	if _, err := Check(deep); err != nil {
		t.Fatalf("depth %d: %v", maxDepth, err)
	}
	if _, err := Check(append([]byte{0x81}, deep...)); err == nil {
		t.Fatal("accepted nesting past the limit")
	}
}

func TestLongLengthIsNotAllocated(t *testing.T) {
	// A declared length far past the data fails without allocating it.
	for _, in := range []string{"5b 00000001 00000000", "7b 00000001 00000000", "a1 7b 00000001 00000000"} {
		if _, err := Check(mustHex(t, in)); err == nil {
			t.Errorf("%s: accepted", in)
		}
	}
}

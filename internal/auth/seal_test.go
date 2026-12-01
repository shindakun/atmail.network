package auth

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testSealer(t *testing.T, b byte) *Sealer {
	t.Helper()
	s, err := NewSealer(bytes.Repeat([]byte{b}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSealRoundTrip(t *testing.T) {
	s := testSealer(t, 1)
	sealed := s.Seal("oauth_sessions", "did:web:a.test session", []byte("secret"))
	got, err := s.Open("oauth_sessions", "did:web:a.test session", sealed)
	if err != nil || string(got) != "secret" {
		t.Fatalf("open: %q, %v", got, err)
	}
	if bytes.Contains(sealed, []byte("secret")) {
		t.Fatal("plaintext in sealed value")
	}
	if again := s.Seal("oauth_sessions", "did:web:a.test session", []byte("secret")); bytes.Equal(again, sealed) {
		t.Fatal("two seals share a nonce")
	}
}

func TestOpenRefuses(t *testing.T) {
	s := testSealer(t, 1)
	sealed := s.Seal("oauth_sessions", "row-a", []byte("secret"))
	flipped := append([]byte{}, sealed...)
	flipped[len(flipped)-1] ^= 1
	cases := map[string]func() ([]byte, error){
		"another row":   func() ([]byte, error) { return s.Open("oauth_sessions", "row-b", sealed) },
		"another table": func() ([]byte, error) { return s.Open("oauth_requests", "row-a", sealed) },
		"another key":   func() ([]byte, error) { return testSealer(t, 2).Open("oauth_sessions", "row-a", sealed) },
		"changed byte":  func() ([]byte, error) { return s.Open("oauth_sessions", "row-a", flipped) },
		"short":         func() ([]byte, error) { return s.Open("oauth_sessions", "row-a", sealed[:10]) },
		"empty":         func() ([]byte, error) { return s.Open("oauth_sessions", "row-a", nil) },
	}
	for name, open := range cases {
		if _, err := open(); !errors.Is(err, ErrSealed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMAC(t *testing.T) {
	a, b := testSealer(t, 1), testSealer(t, 2)
	if !bytes.Equal(a.MAC([]byte("t")), a.MAC([]byte("t"))) || bytes.Equal(a.MAC([]byte("t")), b.MAC([]byte("t"))) || bytes.Equal(a.MAC([]byte("t")), a.MAC([]byte("u"))) {
		t.Fatal("MAC is not keyed or not deterministic")
	}
}

func TestLoadKey(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(p, mode)
		return p
	}
	good := strings.Repeat("ab", 32)
	if _, err := LoadKey(write("ok", good+"\n", 0o600)); err != nil {
		t.Fatalf("good key: %v", err)
	}
	for name, p := range map[string]string{
		"world readable": write("open", good, 0o644),
		"short":          write("short", "abcd", 0o600),
		"not hex":        write("nothex", strings.Repeat("zz", 32), 0o600),
		"missing":        filepath.Join(dir, "none"),
	} {
		if _, err := LoadKey(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

package lthash

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/shindakun/atmail.network/internal/conformance"
)

// The upstream known answer (lthash.test.ts:68-72).
func TestUpstreamKnownAnswer(t *testing.T) {
	d := new(Hash).Add("one").Add("two").Digest()
	if got, want := hex.EncodeToString(d[:]), "ae05cb6d224379d9710c290c8529945c5b0e0fde9ead30b9699057ce701c63e7"; got != want {
		t.Fatalf("digest %s, want %s", got, want)
	}
}

func TestVectors(t *testing.T) {
	b, err := conformance.Read("spaces/ops.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		LtHash []struct {
			Name   string   `json:"name"`
			Add    []string `json:"add"`
			Remove []string `json:"remove"`
			Digest string   `json:"digest"`
			State  string   `json:"state"`
		} `json:"lthash"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.LtHash) == 0 {
		t.Fatal("no lthash vectors")
	}
	for _, c := range file.LtHash {
		t.Run(c.Name, func(t *testing.T) {
			h := &Hash{}
			for _, e := range c.Add {
				h.Add(e)
			}
			for _, e := range c.Remove {
				h.Remove(e)
			}
			if d := h.Digest(); hex.EncodeToString(d[:]) != c.Digest {
				t.Errorf("digest %x, want %s", d, c.Digest)
			}
			if c.State != "" {
				want, err := base64.StdEncoding.DecodeString(c.State)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(h.State(), want) {
					t.Error("state differs")
				}
			}
		})
	}
}

func TestEmpty(t *testing.T) {
	h := &Hash{}
	if !h.IsEmpty() {
		t.Fatal("zero value is not empty")
	}
	if d, want := h.Digest(), sha256.Sum256(make([]byte, StateSize)); d != want {
		t.Fatalf("empty digest %x, want %x", d, want)
	}
	h.Add("a").Remove("a")
	if !h.IsEmpty() {
		t.Fatal("add then remove is not empty")
	}
}

func TestOrderIndependent(t *testing.T) {
	a := new(Hash).Add("x").Add("y").Remove("z").Add("z")
	b := new(Hash).Remove("z").Add("y").Add("z").Add("x")
	if !a.Equal(b) || a.Digest() != b.Digest() {
		t.Fatal("state depends on operation order")
	}
	if a.Equal(new(Hash).Add("x")) {
		t.Fatal("different sets compare equal")
	}
}

// Removing an element not in the set wraps mod 2^16; adding it back restores
// the empty state.
func TestRemoveBeforeAdd(t *testing.T) {
	h := new(Hash).Remove("ghost")
	if h.IsEmpty() {
		t.Fatal("remove changed nothing")
	}
	if !h.Add("ghost").IsEmpty() {
		t.Fatal("add after remove is not empty")
	}
}

func TestFromState(t *testing.T) {
	h := new(Hash).Add("one").Add("two")
	back, err := FromState(h.State())
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(h) {
		t.Fatal("state round trip differs")
	}
	for _, s := range [][]byte{nil, {}} {
		e, err := FromState(s)
		if err != nil || !e.IsEmpty() {
			t.Fatalf("FromState(%v) = %v, %v; want empty", s, e, err)
		}
	}
	for _, n := range []int{1, StateSize - 1, StateSize + 1} {
		if _, err := FromState(make([]byte, n)); err == nil {
			t.Errorf("FromState accepted %d bytes", n)
		}
	}
}

// State is a copy: changing it leaves the hash alone.
func TestStateIsCopy(t *testing.T) {
	h := new(Hash).Add("one")
	s := h.State()
	s[0]++
	if bytes.Equal(s, h.State()) {
		t.Fatal("State returned internal storage")
	}
}

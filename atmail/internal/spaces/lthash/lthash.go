// Package lthash implements the homomorphic set hash of a Spaces repo, as
// @atproto/space lthash.ts defines it.
//
// Each element expands with the BLAKE3 XOF to 1,024 little-endian u16 lanes.
// Add and remove are lane-wise addition and subtraction mod 2^16, so the state
// depends only on the current set, not on the order of operations. The digest
// is the SHA-256 of the 2,048-byte state.
package lthash

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"

	"lukechampine.com/blake3"
)

// Size constants.
const (
	Lanes     = 1024
	StateSize = Lanes * 2 // bytes
)

// Hash is an LtHash state. The zero value is the empty set.
type Hash struct {
	lanes [Lanes]uint16
}

// FromState returns the hash with a persisted state. An empty state gives the
// empty set.
func FromState(state []byte) (*Hash, error) {
	h := &Hash{}
	if len(state) == 0 {
		return h, nil
	}
	if len(state) != StateSize {
		return nil, fmt.Errorf("lthash: state must be %d bytes, got %d", StateSize, len(state))
	}
	for i := range h.lanes {
		h.lanes[i] = binary.LittleEndian.Uint16(state[2*i:])
	}
	return h, nil
}

// Add adds element to the set.
func (h *Hash) Add(element string) *Hash {
	x := expand(element)
	for i := range h.lanes {
		h.lanes[i] += binary.LittleEndian.Uint16(x[2*i:])
	}
	return h
}

// Remove removes element from the set.
func (h *Hash) Remove(element string) *Hash {
	x := expand(element)
	for i := range h.lanes {
		h.lanes[i] -= binary.LittleEndian.Uint16(x[2*i:])
	}
	return h
}

// State returns the 2,048-byte state, for persistence.
func (h *Hash) State() []byte {
	out := make([]byte, StateSize)
	for i, v := range h.lanes {
		binary.LittleEndian.PutUint16(out[2*i:], v)
	}
	return out
}

// Digest returns the SHA-256 of the state.
func (h *Hash) Digest() [32]byte { return sha256.Sum256(h.State()) }

// IsEmpty reports whether the state is all zero.
func (h *Hash) IsEmpty() bool { return h.lanes == [Lanes]uint16{} }

// Equal reports whether h and o hold the same state.
func (h *Hash) Equal(o *Hash) bool { return h.lanes == o.lanes }

func expand(element string) []byte {
	x := blake3.New(StateSize, nil)
	_, _ = x.Write([]byte(element)) // A blake3 Hasher never returns an error.
	return x.Sum(nil)
}

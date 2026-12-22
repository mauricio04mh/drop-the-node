// Package placement decides where each object lives: rendezvous (highest
// random weight) hashing.
//
// Every store gets a score for every object, SHA-256(store name ‖ 0x00 ‖
// object id), and the object's placement order is the stores sorted by score,
// highest first. Writes go to the first N live stores of that order; reads
// walk it. Every process computes the same order from the same member list,
// and the order uses logical names, so a restarted store keeps its place.
package placement

import (
	"bytes"
	"crypto/sha256"
	"slices"
)

func score(store, objID string) [sha256.Size]byte {
	b := make([]byte, 0, len(store)+1+len(objID))
	b = append(b, store...)
	b = append(b, 0) // no two (name, id) pairs hash the same bytes
	b = append(b, objID...)
	return sha256.Sum256(b)
}

// Order returns all stores, from the most to the least preferred for objID.
// The input slice is not modified.
func Order(objID string, stores []string) []string {
	type scored struct {
		name  string
		score [sha256.Size]byte
	}
	s := make([]scored, len(stores))
	for i, name := range stores {
		s[i] = scored{name, score(name, objID)}
	}
	slices.SortStableFunc(s, func(a, b scored) int {
		return bytes.Compare(b.score[:], a.score[:])
	})
	out := make([]string, len(s))
	for i, x := range s {
		out[i] = x.name
	}
	return out
}

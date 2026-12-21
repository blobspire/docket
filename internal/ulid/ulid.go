// Package ulid makes ULIDs: 26-character, time-sortable, unique IDs
// (48-bit millisecond timestamp + 80 random bits, Crockford base32).
package ulid

import (
	"crypto/rand"
	"math/big"
	"strings"
	"sync"
	"time"
)

const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// New returns a ULID for time t. Two made one after the other in the same
// millisecond (on one goroutine) sort in that order: the second's random
// part is the first's plus one, so the records a docket command writes in
// turn are applied in turn. Its random part can be guessed from the last
// one: use Fresh for an id that must not be.
func New(t time.Time) string {
	var b [16]byte
	ms := uint64(t.UnixMilli())
	for i := 0; i < 6; i++ {
		b[i] = byte(ms >> (8 * (5 - i)))
	}
	mu.Lock()
	defer mu.Unlock()
	if ms == lastMs && increment(&last) {
		copy(b[6:], last[:])
		return encode(b)
	}
	b = fresh(t)
	lastMs = ms
	copy(last[:], b[6:])
	return encode(b)
}

// Fresh is New with a random part of its own, never one derived from the
// last: for an id whose random part must be unguessable.
func Fresh(t time.Time) string { return encode(fresh(t)) }

// fresh is a ULID's bytes for t with a random part of its own.
func fresh(t time.Time) [16]byte {
	var b [16]byte
	ms := uint64(t.UnixMilli())
	for i := 0; i < 6; i++ {
		b[i] = byte(ms >> (8 * (5 - i)))
	}
	if _, err := rand.Read(b[6:]); err != nil {
		panic("ulid: no randomness: " + err.Error())
	}
	return b
}

var (
	mu     sync.Mutex
	lastMs uint64
	last   [10]byte
)

// increment adds one to r, reporting false (and leaving it) if it would
// overflow.
func increment(r *[10]byte) bool {
	for i := len(r) - 1; i >= 0; i-- {
		if r[i] < 0xff {
			r[i]++
			for j := i + 1; j < len(r); j++ {
				r[j] = 0
			}
			return true
		}
	}
	return false
}

func encode(b [16]byte) string {
	n := new(big.Int).SetBytes(b[:])
	base := big.NewInt(32)
	mod := new(big.Int)
	out := make([]byte, 26)
	for i := 25; i >= 0; i-- {
		n.DivMod(n, base, mod)
		out[i] = alphabet[mod.Int64()]
	}
	return string(out)
}

// ItemID returns a short, human-friendly item ID such as "dk-7f3k9q2m", taken
// from the random part of a fresh ULID. 40 random bits is plenty for one
// person's queue, and minting it where an item is filed means the ID is the
// same everywhere without asking the server.
func ItemID() string {
	return "dk-" + strings.ToLower(encode(fresh(time.Now()))[10:18])
}

// ShortID is ItemID with another prefix, e.g. "idea-7f3k9q2m".
func ShortID(prefix string) string {
	return prefix + "-" + strings.ToLower(encode(fresh(time.Now()))[10:18])
}

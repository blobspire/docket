package ulid

import (
	"regexp"
	"testing"
	"time"
)

var valid = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)

func TestFormat(t *testing.T) {
	for i := 0; i < 1000; i++ {
		id := New(time.Now())
		if !valid.MatchString(id) {
			t.Fatalf("bad ULID %q", id)
		}
	}
}

func TestSortsByTime(t *testing.T) {
	a := New(time.UnixMilli(1_700_000_000_000))
	b := New(time.UnixMilli(1_700_000_000_001))
	if !(a < b) {
		t.Fatalf("expected %s < %s", a, b)
	}
}

func TestUnique(t *testing.T) {
	seen := map[string]bool{}
	now := time.Now()
	for i := 0; i < 10000; i++ {
		id := New(now)
		if seen[id] {
			t.Fatalf("duplicate %s", id)
		}
		seen[id] = true
	}
}

func TestItemID(t *testing.T) {
	re := regexp.MustCompile(`^dk-[0-9a-hjkmnp-tv-z]{8}$`)
	for i := 0; i < 100; i++ {
		if id := ItemID(); !re.MatchString(id) {
			t.Fatalf("bad item id %q", id)
		}
	}
}

// Made in the same millisecond, ULIDs still sort in the order they were made.
func TestSameMillisecondSortsInOrder(t *testing.T) {
	at := time.Now()
	prev := New(at)
	for i := 0; i < 1000; i++ {
		id := New(at)
		if id <= prev || !valid.MatchString(id) {
			t.Fatalf("made after %s in the same millisecond: %s", prev, id)
		}
		prev = id
	}
}

// Item ids made in the same millisecond still differ in what they keep.
func TestItemIDsInOneMillisecondDiffer(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		New(time.Now()) // a ULID in between mustn't make the next id predictable
		id := ItemID()
		if seen[id] {
			t.Fatalf("item id %s made twice", id)
		}
		seen[id] = true
	}
}

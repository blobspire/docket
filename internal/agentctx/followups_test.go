package agentctx

import (
	"testing"
	"time"
)

// #23: docket list replays this machine's filings and closings in the order
// the server applies them (by record id), not the order two racing docket
// processes wrote them here.
func TestReplayFollowsServerRecordOrder(t *testing.T) {
	now := time.Now().Unix()
	open := func(o Overlay) bool {
		for _, it := range (Context{}).Merged(o).Open {
			if it.ID == "dk-filed001" {
				return true
			}
		}
		return false
	}
	// A filed --key ci (record 01A…), B ran done --key ci (01B…) but wrote
	// its entry here first: the server files, then closes it.
	o := Overlay{
		Closed: []Closed{{Key: "ci", Project: "p", RecordID: "01B", At: now}},
		Filed:  []Item{{ID: "dk-filed001", Key: "ci", Project: "p", CreatedAt: now, Record: "01A"}},
	}
	if open(o) {
		t.Fatal("docket list shows dk-filed001 open; the server applies its filing (01A) before the done (01B)")
	}
	// The other way round: the done came first and closed nothing.
	o.Closed[0].RecordID, o.Filed[0].Record = "01A", "01B"
	if !open(o) {
		t.Fatal("docket list hides dk-filed001; the done (01A) came before its filing (01B)")
	}
	// An older docket's filing (no record id) came before anything this one
	// recorded.
	o = Overlay{
		Closed: []Closed{{Key: "ci", Project: "p", RecordID: "01A", At: now - 5}},
		Filed:  []Item{{ID: "dk-filed001", Key: "ci", Project: "p", CreatedAt: now}},
	}
	if open(o) {
		t.Fatal("an older docket's filing replayed after a newer closing")
	}
}

// Review round 1: an overlay the previous release wrote (filings without a
// record id, every entry numbered by seq) replays in its seq order after
// the upgrade, ahead of this release's entries.
func TestOlderOverlayKeepsItsOrder(t *testing.T) {
	now := time.Now().Unix()
	ids := func(o Overlay) []string {
		var out []string
		for _, it := range (Context{}).Merged(o).Open {
			out = append(out, it.ID)
		}
		return out
	}
	// The old binary: file --key ci, done --key ci, file --key ci again.
	o := Overlay{
		Filed:  []Item{{ID: "dk-old00001", Key: "ci", Project: "p", CreatedAt: now, Seq: 1}, {ID: "dk-old00002", Key: "ci", Project: "p", CreatedAt: now, Seq: 3}},
		Closed: []Closed{{Key: "ci", Project: "p", RecordID: "01ZZZZ", At: now, Seq: 2}},
	}
	if got := ids(o); len(got) != 1 || got[0] != "dk-old00002" {
		t.Fatalf("an older docket's file, done, file: open = %v, want dk-old00002", got)
	}
	// This release then closes it: by record id, after all of those.
	o.Closed = append(o.Closed, Closed{ID: "dk-old00002", RecordID: "01AAAA", At: now})
	if got := ids(o); len(got) != 0 {
		t.Fatalf("closed after the upgrade: open = %v", got)
	}
}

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

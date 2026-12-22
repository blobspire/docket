package agentctx

import (
	"fmt"
	"os"
	"path/filepath"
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

// Review round 2: this docket keeps numbering overlay entries (seq) as it
// writes them, so a rollback to the previous release within a day and a
// half replays them in order; this release replays its own by record id.
func TestOverlayKeepsSeqForARollback(t *testing.T) {
	t.Setenv("DOCKET_HOME", t.TempDir())
	now := time.Now().Unix()
	// Written by the previous release: numbered 1 and 2.
	os.MkdirAll(filepath.Dir(overlayPath()), 0o700)
	old := fmt.Sprintf(`{"filed":[{"id":"dk-old00001","key":"ci","project":"p","created_at":%d,"seq":1}],"seq":2}`, now)
	if err := os.WriteFile(overlayPath(), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	// This release: a filing and a closing, written in the opposite order
	// of their records (two processes).
	Remember(func(o *Overlay) {
		o.Closed = append(o.Closed, Closed{ID: "dk-new00001", RecordID: "01B", At: now})
	})
	Remember(func(o *Overlay) {
		o.Filed = append(o.Filed, Item{ID: "dk-new00001", Key: "k2", Project: "p", CreatedAt: now, Record: "01A"})
	})
	o := LoadOverlay()
	if o.Seq != 4 || o.Filed[0].Seq != 1 || o.Closed[0].Seq != 3 || o.Filed[1].Seq != 4 || !o.Filed[1].ByRecord || !o.Closed[0].ByRecord || o.Filed[0].ByRecord {
		t.Fatalf("overlay numbering: %+v", o)
	}
	// This release replays by record: filed (01A), then closed (01B).
	if open := (Context{}).Merged(o).Open; len(open) != 1 || open[0].ID != "dk-old00001" {
		t.Fatalf("open = %+v, want only dk-old00001", open)
	}
}

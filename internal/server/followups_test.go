package server

// Tests for the follow-ups in issues #11 and #23.

import (
	"encoding/json"
	"net/url"
	"sync"
	"testing"

	"github.com/blobspire/docket/internal/store"
)

// #11: two actions on one item at the same moment each get their own
// decision id back, so one toast's Undo never takes back the other's.
func TestActReturnsItsOwnDecision(t *testing.T) {
	e := newEnv(t, "")
	e.s.st.UpsertItem(store.Item{ID: "dk-t4000001", Kind: "issue", Title: "disk full", Project: "w", SessionID: "s", Machine: "box", Source: "cli"})
	for i := 0; i < 100; i++ {
		var wg sync.WaitGroup
		got := make([]string, 2)
		start := make(chan struct{})
		for j := 0; j < 2; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				rec := postForm(e, "/item/dk-t4000001/act", url.Values{"action": {"snooze"}, "until": {"hour"}})
				var out map[string]string
				json.Unmarshal(rec.Body.Bytes(), &out)
				got[j] = out["decision"]
			}()
		}
		close(start)
		wg.Wait()
		if got[0] == "" || got[1] == "" || got[0] == got[1] {
			t.Fatalf("round %d: two concurrent snoozes were told decision ids %q", i, got)
		}
	}
	// Nothing logged (a move to where it already is): no id to undo.
	rec := postForm(e, "/item/dk-t4000001/act", url.Values{"action": {"reclassify"}, "project": {"w"}})
	var out map[string]string
	json.Unmarshal(rec.Body.Bytes(), &out)
	if out["ok"] != "1" || out["decision"] != "" {
		t.Fatalf("a move to the same project = %v; want ok and no decision", out)
	}
}

package server

// Review round 6 (8c815bc) probes.

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// R6-1: Reopen of a delivered hand-off Cole closed (Done on a delivered
// item: its undo brings it back to "delivered", which isn't in the unique
// key index), after the agent filed the same key again (a new open item).
// The undo alone succeeds (no collision: delivered is not indexed), and
// 8c815bc's reopen did exactly that undo; 8c815bc's KeyTaken pre-check
// refuses the Reopen though nothing would collide.
func TestRound6ReopenDeliveredHandOffRefusedByKeyTaken(t *testing.T) {
	for _, mode := range []string{"reopen", "undo-only (pre-8c815bc reopen path)"} {
		e := newEnv(t, "")
		liveSession(e, "s")
		id, id2 := "dk-r6rd0001", "dk-r6rd0002"
		e.file(t, "s", record.Item{ID: id, Kind: "human_task", Title: "rotate", Project: "w", Key: "rot"})
		if err := e.s.Decide(id, Action{Kind: "handoff"}); err != nil {
			t.Fatal(err)
		}
		confirmAnswer(t, e, id) // delivered
		did, err := e.s.DecideLogged(id, Action{Kind: "done"})
		if err != nil {
			t.Fatal(err)
		}
		e.file(t, "s", record.Item{ID: id2, Kind: "human_task", Title: "rotate", Project: "w", Key: "rot"})
		if it, ok, _ := e.s.st.GetItem(id2); !ok || it.Status != "open" {
			t.Fatalf("re-filing didn't make a new open item: %+v %v", it.Status, ok)
		}
		if mode == "reopen" {
			err = e.s.Decide(id, Action{Kind: "reopen"})
		} else {
			err = e.s.Decide(id, Action{Kind: "undo", Decision: did})
		}
		it, _, _ := e.s.st.GetItem(id)
		t.Logf("%s: err=%v; status now %s", mode, err, it.Status)
		r4Dump(t, e, id)
		if mode == "reopen" && err != nil && it.Status != "delivered" {
			t.Errorf("Reopen refused (%v), though undoing the Done (status back to delivered) doesn't collide with %s", err, id2)
		}
	}
}

// R6-2: the same with Dismiss and noise, and a Done on a confirmed answer
// (non-hand-off question answered then delivered).
func TestRound6ReopenDeliveredOtherClosesKeyTaken(t *testing.T) {
	for i, kind := range []string{"dismiss"} { // (noise refuses a delivered answer)
		e := newEnv(t, "")
		liveSession(e, "s")
		id, id2 := fmt.Sprintf("dk-r6ro%04d", i), fmt.Sprintf("dk-r6rp%04d", i)
		e.file(t, "s", record.Item{ID: id, Kind: "human_task", Title: "rotate", Project: "w", Key: "rot"})
		e.s.Decide(id, Action{Kind: "handoff"})
		confirmAnswer(t, e, id)
		if err := e.s.Decide(id, Action{Kind: kind}); err != nil {
			t.Fatal(err)
		}
		e.file(t, "s", record.Item{ID: id2, Kind: "human_task", Title: "rotate", Project: "w", Key: "rot"})
		err := e.s.Decide(id, Action{Kind: "reopen"})
		it, _, _ := e.s.st.GetItem(id)
		t.Logf("%s then reopen: err=%v status=%s", kind, err, it.Status)
		if err != nil {
			t.Errorf("%s: Reopen refused by KeyTaken though undo would restore 'delivered' (no collision)", kind)
		}
	}
}

// R6-3: AgentClose racing Undo, with each close kind and on a pending vs a
// delivered hand-off: the agent's close must survive, nothing goes back on
// the queue, and no stop is left pending for an item the agent closed.
func TestRound6UndoRacesAgentCloseMatrix(t *testing.T) {
	n := 40
	for _, kind := range []string{"done", "dismiss", "noise", "stash", "unstash"} {
		for _, delivered := range []bool{false, true} {
			if kind == "noise" && delivered {
				continue // refused on a delivered answer
			}
			e := newEnv(t, "")
			liveSession(e, "s")
			lost, pendingAnswer := 0, 0
			for i := 0; i < n; i++ {
				id := fmt.Sprintf("dk-r6%s%v%03d", kind[:2], delivered, i)
				round2HandOff(t, e, id, "s", "box")
				if delivered {
					confirmAnswer(t, e, id)
				}
				if kind == "unstash" { // Remove from the Stash
					if err := e.s.Decide(id, Action{Kind: "stash"}); err != nil {
						t.Fatal(err)
					}
				}
				did, err := e.s.DecideLogged(id, Action{Kind: kind})
				if err != nil {
					t.Fatalf("%s: %v", kind, err)
				}
				var wg sync.WaitGroup
				wg.Add(2)
				go func() { defer wg.Done(); r4AgentDone(t, e, "s", id, "did it") }()
				go func() { defer wg.Done(); e.s.Decide(id, Action{Kind: "undo", Decision: did}) }()
				wg.Wait()
				it, _, _ := e.s.st.GetItem(id)
				if it.Status != "done" {
					lost++
					if lost <= 2 {
						r4Dump(t, e, id)
					}
				}
				if len(deliveriesOf(t, e, id, "answer", "pending")) > 0 {
					pendingAnswer++
					if pendingAnswer <= 2 {
						r4Dump(t, e, id)
					}
				}
			}
			t.Logf("%s delivered=%v: lost %d/%d, answer pending %d", kind, delivered, lost, n, pendingAnswer)
			if lost > 0 || pendingAnswer > 0 {
				t.Errorf("%s delivered=%v: agent's close lost %d, answer pending %d", kind, delivered, lost, pendingAnswer)
			}
		}
	}
}

// R6-4: ClosedHow vs AgentClosedToo over the cases where they could
// disagree: the agent closes in the same second as the human (>=), and a
// close via stash, Remove, and an expiry.
func TestRound6ClosedHowAgreesWithAgentClosedToo(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	for i, kind := range []string{"done", "dismiss", "noise", "stash", "unstash"} {
		id := fmt.Sprintf("dk-r6ch%04d", i)
		e.file(t, "s", record.Item{ID: id, Kind: "human_task", Title: "t", Project: "w"})
		if kind == "unstash" {
			e.s.Decide(id, Action{Kind: "stash"})
			e.s.Decide(id, Action{Kind: "reopen"})
		}
		if kind == "unstash" {
			e.s.Decide(id, Action{Kind: "stash"})
		}
		if err := e.s.Decide(id, Action{Kind: kind}); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		r4AgentDone(t, e, "s", id, "")
		it, _, _ := e.s.st.GetItem(id)
		too := store.AgentClosedToo(it, e.s.st.ClosingDecisionOf(id))
		how := closedHowOf(e, id)
		t.Logf("%s: status=%s AgentClosedToo=%v ClosedHow=%q", kind, it.Status, too, how)
	}
}

// R6-5: Done, then Stash of the closed item (kept on the Stash), the agent
// files the key again, Cole presses Reopen: refused by the key, but the
// stash-peeling loop has already undone the stash, so the item has left
// the Stash though the Reopen failed.
func TestRound6RefusedReopenStillPeelsTheStash(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id, id2 := "dk-r6ps0001", "dk-r6ps0002"
	e.file(t, "s", record.Item{ID: id, Kind: "human_task", Title: "rotate", Project: "w", Key: "rot"})
	if err := e.s.Decide(id, Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Decide(id, Action{Kind: "stash"}); err != nil {
		t.Fatal(err)
	}
	e.file(t, "s", record.Item{ID: id2, Kind: "human_task", Title: "rotate", Project: "w", Key: "rot"})
	before, _, _ := e.s.st.GetItem(id)
	beforeTop := e.s.st.LastDecision(id)
	err := e.s.Decide(id, Action{Kind: "reopen"})
	after, _, _ := e.s.st.GetItem(id)
	t.Logf("reopen: %v; before: status=%s stashed=%v last=%q; after: status=%s stashed=%v last=%q",
		err, before.Status, before.StashedAt > 0, beforeTop, after.Status, after.StashedAt > 0, e.s.st.LastDecision(id))
	if err != nil && (before.StashedAt > 0) != (after.StashedAt > 0) {
		t.Errorf("a refused Reopen took the item off the Stash")
	}
}

// R6-6: render the sheet banner and the Stash row for the agent-close states.
func TestRound6RenderSheets(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	banner := func(id string) string {
		b := getOK(t, e, "/item/"+id)
		i := strings.Index(b, `data-part="state"`)
		if i < 0 {
			return "(no state banner)"
		}
		j := strings.Index(b[i:], "</div></div>")
		return b[i : i+j]
	}
	mk := func(id string) { round2HandOff(t, e, id, "s", "box"); confirmAnswer(t, e, id) }
	// 1. Done, agent closes with a note.
	mk("dk-r6sh0001")
	e.s.Decide("dk-r6sh0001", Action{Kind: "done", Text: "did it myself"})
	r4AgentDone(t, e, "s", "dk-r6sh0001", "restarted it.")
	// 2. Dismiss, agent closes without a note.
	mk("dk-r6sh0002")
	e.s.Decide("dk-r6sh0002", Action{Kind: "dismiss"})
	r4AgentDone(t, e, "s", "dk-r6sh0002", "")
	// 3. Done, agent closes, Undo (closed by the agent).
	mk("dk-r6sh0003")
	did, _ := e.s.DecideLogged("dk-r6sh0003", Action{Kind: "done"})
	r4AgentDone(t, e, "s", "dk-r6sh0003", "finished")
	e.s.Decide("dk-r6sh0003", Action{Kind: "undo", Decision: did})
	// 4. Remove from the Stash, agent closes, then stashed again.
	mk("dk-r6sh0004")
	e.s.Decide("dk-r6sh0004", Action{Kind: "stash"})
	e.s.Decide("dk-r6sh0004", Action{Kind: "unstash"})
	r4AgentDone(t, e, "s", "dk-r6sh0004", "")
	e.s.Decide("dk-r6sh0004", Action{Kind: "stash"})
	// 5. Agent closes first (no human close).
	mk("dk-r6sh0005")
	r4AgentDone(t, e, "s", "dk-r6sh0005", "all set")
	for _, id := range []string{"dk-r6sh0001", "dk-r6sh0002", "dk-r6sh0003", "dk-r6sh0004", "dk-r6sh0005"} {
		t.Logf("%s: %s", id, banner(id))
	}
	st := getOK(t, e, "/stash")
	if i := strings.Index(st, "dk-r6sh0004"); i >= 0 {
		k := strings.Index(st[i:], `class="m2">`)
		if k >= 0 {
			t.Logf("stash row: %.120s", st[i+k:])
		}
	}
}

// R6-3: the agent's note on an item the human closed is clipped as ingest
// clips notes: 2000 bytes on a UTF-8 boundary, then "…".
func TestRound6AgentNoteClippedAsBefore(t *testing.T) {
	for _, note := range []string{strings.Repeat("a", 2500), strings.Repeat("é", 1500)} {
		e := newEnv(t, "")
		liveSession(e, "s")
		id := "dk-r6nc0001"
		round2HandOff(t, e, id, "s", "box")
		if err := e.s.Decide(id, Action{Kind: "done"}); err != nil {
			t.Fatal(err)
		}
		r4AgentDone(t, e, "s", id, note)
		it, _, _ := e.s.st.GetItem(id)
		if !strings.HasSuffix(it.AgentNote, "…") || len(it.AgentNote) > 2003 || len(it.AgentNote) < 1990 {
			t.Errorf("%d-byte note kept as %d bytes (ends …: %v)", len(note), len(it.AgentNote), strings.HasSuffix(it.AgentNote, "…"))
		}
	}
}

// R7-1: the agent's docket done lands between Reopen's key check and its
// undo (a delivered hand-off Cole marked Done, a rival holding its key):
// the undo leaves it closed by the agent, which collides; the error says so.
func TestRound7AgentClosesDuringReopen(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id, rival := "dk-r7ac0001", "dk-r7ac0002"
	e.s.st.UpsertItem(store.Item{ID: id, Kind: "human_task", Title: "T", Project: "w", SessionID: "s", Machine: "box", Source: "cli", DedupeKey: "key:w:r7"})
	if err := e.s.Decide(id, Action{Kind: "handoff"}); err != nil {
		t.Fatal(err)
	}
	confirmAnswer(t, e, id)
	if err := e.s.Decide(id, Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	e.s.st.UpsertItem(store.Item{ID: rival, Kind: "ask", Title: "rival", Project: "w", Source: "cli", DedupeKey: "key:w:r7"})
	reopenChecked = func() { r4AgentDone(t, e, "s", id, "") }
	defer func() { reopenChecked = nil }()
	err := e.s.Decide(id, Action{Kind: "reopen"})
	it, _, _ := e.s.st.GetItem(id)
	if err == nil || !strings.Contains(err.Error(), "the agent closed it meanwhile") {
		t.Errorf("reopen: %v", err)
	}
	if it.Status != "done" || it.Resolution != "resolved by the agent" {
		t.Errorf("status %s, resolution %q: want closed by the agent", it.Status, it.Resolution)
	}
}

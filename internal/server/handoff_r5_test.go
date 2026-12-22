package server

// Review round 5 (dd7eb3e) probes.

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

func r5Desk(t *testing.T) (*env, string, string) {
	e, calls := round3DeskEnv(t, "")
	sid := "s-d"
	e.s.st.PatchSession(sid, store.SessionPatch{Machine: store.Str("desk"), Cwd: store.Str("/w"), State: store.Str("idle"), HasPlugin: store.Bool(true), Tmux: store.Str("%1"), Kind: store.Str("interactive")})
	return e, calls, sid
}

func r5DeliveredHandOff(t *testing.T, e *env, id, sid string) {
	t.Helper()
	round2HandOff(t, e, id, sid, "desk")
	e.s.deliverAll(e.ctx)
	for _, d := range deliveriesOf(t, e, id, "answer", "") {
		e.s.st.ConfirmDelivery(d.Nonce)
	}
}

func r5RetryStops(t *testing.T, e *env, calls, id string) int {
	t.Helper()
	e.s.st.DB.Exec(`UPDATE deliveries SET sent_at=sent_at-600 WHERE item_id=? AND kind='done'`, id)
	os.WriteFile(calls, nil, 0o644)
	e.s.deliverAll(e.ctx)
	b, _ := os.ReadFile(calls)
	return strings.Count(string(b), handedBack)
}

// A: the stop went out (unconfirmed); the agent then ran docket done itself.
// dd7eb3e's message: a stop is retried "nor once the agent closed the item
// after it".
func TestRound5StopRetriedAfterAgentClosed(t *testing.T) {
	e, calls, sid := r5Desk(t)
	id := "dk-r5sa0001"
	r5DeliveredHandOff(t, e, id, sid)
	e.s.Decide(id, Action{Kind: "done"})
	e.s.deliverAll(e.ctx) // stop out, unconfirmed
	r4AgentDone(t, e, sid, id, "finished it")
	n := r5RetryStops(t, e, calls, id)
	r4Dump(t, e, id)
	if n > 0 {
		t.Errorf("stop retried (%d) after the agent closed the item itself", n)
	}
}

// B: hand-off kept on the Stash (stash of a delivered item: the closing
// decision per ClosingDecisionOf), then Done (stop out, unconfirmed), the
// agent closes, Cole Undoes (UndoToAgentClose deletes the Done). The
// retry check now sees the kept stash as "the close that stands".
func TestRound5StopRetriedAfterUndoToAgentCloseOverKeptStash(t *testing.T) {
	e, calls, sid := r5Desk(t)
	id := "dk-r5ks0001"
	r5DeliveredHandOff(t, e, id, sid)
	if err := e.s.Decide(id, Action{Kind: "stash"}); err != nil {
		t.Fatal(err)
	}
	did, err := e.s.DecideLogged(id, Action{Kind: "done"})
	if err != nil {
		t.Fatal(err)
	}
	e.s.deliverAll(e.ctx) // stop out, unconfirmed
	r4AgentDone(t, e, sid, id, "")
	if err := e.s.Decide(id, Action{Kind: "undo", Decision: did}); err != nil {
		t.Fatal(err)
	}
	c := e.s.st.ClosingDecisionOf(id)
	t.Logf("closing decision after undo: %+v", c)
	n := r5RetryStops(t, e, calls, id)
	r4Dump(t, e, id)
	if n > 0 {
		t.Errorf("stop retried (%d): its close was undone (and the agent closed it)", n)
	}
}

// B2: same without the stash: control.
func TestRound5StopNotRetriedAfterUndoToAgentClose(t *testing.T) {
	e, calls, sid := r5Desk(t)
	id := "dk-r5nk0001"
	r5DeliveredHandOff(t, e, id, sid)
	did, _ := e.s.DecideLogged(id, Action{Kind: "done"})
	e.s.deliverAll(e.ctx)
	r4AgentDone(t, e, sid, id, "")
	e.s.Decide(id, Action{Kind: "undo", Decision: did})
	if n := r5RetryStops(t, e, calls, id); n > 0 {
		t.Errorf("stop retried (%d)", n)
	}
}

// C: P6 variant: the "took that back" note is still pending (not delivered)
// when Cole closes again.
func TestRound5StopRetryRecloseBeforeTookBackOut(t *testing.T) {
	e, calls, sid := r5Desk(t)
	id := "dk-r5tb0001"
	r5DeliveredHandOff(t, e, id, sid)
	did, _ := e.s.DecideLogged(id, Action{Kind: "done"})
	e.s.deliverAll(e.ctx) // stop 1 out
	e.s.Decide(id, Action{Kind: "undo", Decision: did})
	e.s.Decide(id, Action{Kind: "dismiss"})
	e.s.deliverAll(e.ctx)
	n := r5RetryStops(t, e, calls, id)
	r4Dump(t, e, id)
	if n > 1 {
		t.Errorf("stops retried: %d", n)
	}
}

// D: TOCTOU. decide reads the item (agentToo) before the undo's
// transaction; the agent's close (SetAgentClose logs no decision, so
// expect doesn't catch it) can land in between. Then UndoIf restores the
// withdrawn hand-off to pending and wipes agent_closed_at: the agent's close
// is lost and the hand-off goes out to an agent that closed the item.
func TestRound5UndoRacesAgentClose(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	lost := 0
	n := 300
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("dk-r5rc%04d", i)
		round2HandOff(t, e, id, "s", "box") // pending
		did, err := e.s.DecideLogged(id, Action{Kind: "done"})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); r4AgentDone(t, e, "s", id, "did it") }()
		go func() { defer wg.Done(); e.s.Decide(id, Action{Kind: "undo", Decision: did}) }()
		wg.Wait()
		it, _, _ := e.s.st.GetItem(id)
		if it.Status != "done" {
			lost++
			if lost <= 3 {
				r4Dump(t, e, id)
			}
		}
	}
	t.Logf("agent's close lost in %d/%d races", lost, n)
	if lost > 0 {
		t.Errorf("Undo racing the agent's close lost the close %d times (hand-off pending again)", lost)
	}
}

// E: ClosedHow after a rollback left agent_closed_at (stale) and Cole closes
// again: the sheet says "the agent closed it too" though AgentClosedToo
// (which Undo uses) says no.
func TestRound5ClosedHowStaleAgentClosedAt(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id := "dk-r5ch0001"
	round2HandOff(t, e, id, "s", "box")
	confirmAnswer(t, e, id)
	e.s.Decide(id, Action{Kind: "done"})
	r4AgentDone(t, e, "s", id, "")
	it, _, _ := e.s.st.GetItem(id)
	saved := it.AgentClosedAt
	e.s.st.UndoIf(id, 0) // the old binary's undo (leaves the columns)
	e.s.st.DB.Exec(`UPDATE items SET agent_closed_at=? WHERE id=?`, saved-60, id)
	e.s.Decide(id, Action{Kind: "done"})
	it, _, _ = e.s.st.GetItem(id)
	too := store.AgentClosedToo(it, e.s.st.ClosingDecisionOf(id))
	how := closedHowOf(e, id)
	t.Logf("AgentClosedToo=%v ClosedHow=%q", too, how)
	if !too && strings.Contains(how, "agent closed it too") {
		t.Errorf("sheet says %q but the agent's close is stale (AgentClosedToo false)", how)
	}
}

// D0: the two serial orders of D, as controls.
func TestRound5UndoAgentCloseSerialOrders(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	for i, agentFirst := range []bool{true, false} {
		id := fmt.Sprintf("dk-r5so%04d", i)
		round2HandOff(t, e, id, "s", "box")
		did, _ := e.s.DecideLogged(id, Action{Kind: "done"})
		if agentFirst {
			r4AgentDone(t, e, "s", id, "did it")
			e.s.Decide(id, Action{Kind: "undo", Decision: did})
		} else {
			e.s.Decide(id, Action{Kind: "undo", Decision: did})
			r4AgentDone(t, e, "s", id, "did it")
		}
		r4Dump(t, e, id)
		if it, _, _ := e.s.st.GetItem(id); it.Status != "done" {
			t.Errorf("agentFirst=%v: status %s", agentFirst, it.Status)
		}
	}
}

func TestRound5UndoRacesAgentCloseDebug(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("dk-r5rd%04d", i)
		round2HandOff(t, e, id, "s", "box")
		did, _ := e.s.DecideLogged(id, Action{Kind: "done"})
		var wg sync.WaitGroup
		var uerr error
		wg.Add(2)
		go func() { defer wg.Done(); r4AgentDone(t, e, "s", id, "did it") }()
		go func() { defer wg.Done(); uerr = e.s.Decide(id, Action{Kind: "undo", Decision: did}) }()
		wg.Wait()
		var unproc, procd int
		e.s.st.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE processed=0`).Scan(&unproc)
		e.s.st.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE processed<>0 AND body LIKE '%' || ? || '%' AND event='cli.done'`, id).Scan(&procd)
		t.Logf("undo err=%v unprocessed events=%d agent done processed=%d", uerr, unproc, procd)
		r4Dump(t, e, id)
	}
}

// F: the deliverer has the hand-off in hand; Cole Done (withdraws it), the
// agent closes, Cole Undo (to the agent's close); then the deliverer's
// markSent lands. No stop should be queued (the agent closed it), and the
// item stays closed by the agent.
func TestRound5InHandHandOffAfterUndoToAgentClose(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id := "dk-r5ih0001"
	round2HandOff(t, e, id, "s", "box")
	inHand := deliveriesOf(t, e, id, "answer", "pending")[0]
	did, _ := e.s.DecideLogged(id, Action{Kind: "done"})
	r4AgentDone(t, e, "s", id, "")
	if err := e.s.Decide(id, Action{Kind: "undo", Decision: did}); err != nil {
		t.Fatal(err)
	}
	e.s.markSent(inHand, "mailbox")
	e.s.st.ConfirmDelivery(inHand.Nonce)
	r4Dump(t, e, id)
	it, _, _ := e.s.st.GetItem(id)
	if it.Status != "done" {
		t.Errorf("status %s", it.Status)
	}
	if n := len(deliveriesOf(t, e, id, "done", "")); n > 0 {
		t.Errorf("a stop was queued (%d) for an item the agent closed", n)
	}
}

// G: Undo to the agent's close, then the agent files the same key again
// (a new item), then Cole presses Reopen on the old one: refused by the key
// (expected), and nothing changes.
func TestRound5ReopenAfterUndoToAgentCloseWithRefiledKey(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	e.file(t, "s", recordItem("dk-r5rk0001"))
	did, _ := e.s.DecideLogged("dk-r5rk0001", Action{Kind: "done"})
	r4AgentDone(t, e, "s", "dk-r5rk0001", "did it")
	if err := e.s.Decide("dk-r5rk0001", Action{Kind: "undo", Decision: did}); err != nil {
		t.Fatal(err)
	}
	e.file(t, "s", recordItem("dk-r5rk0002"))
	err := e.s.Decide("dk-r5rk0001", Action{Kind: "reopen"})
	r4Dump(t, e, "dk-r5rk0001")
	t.Logf("reopen: %v", err)
	if it, _, _ := e.s.st.GetItem("dk-r5rk0001"); it.Status != "done" || it.Resolution != "did it" {
		t.Errorf("after a refused reopen: %s %q", it.Status, it.Resolution)
	}
}

func recordItem(id string) record.Item {
	return record.Item{ID: id, Kind: "human_task", Title: "rotate", Project: "w", Key: "rot"}
}

// H: Reopen of an item Cole closed and the agent closed too, after the
// agent re-filed its key (a new open item). The Reopen is refused by the key,
// but its first step (Undo to the agent's close) has committed: Cole's
// close is gone though his Reopen failed.
func TestRound5RefusedReopenStillUndoesTheClose(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	e.file(t, "s", recordItem("dk-r5rh0001"))
	e.s.Decide("dk-r5rh0001", Action{Kind: "done", Text: "did it myself"})
	r4AgentDone(t, e, "s", "dk-r5rh0001", "rotated")
	e.file(t, "s", recordItem("dk-r5rh0002"))
	beforeHow := closedHowOf(e, "dk-r5rh0001")
	beforeTop := e.s.st.LastDecision("dk-r5rh0001")
	err := e.s.Decide("dk-r5rh0001", Action{Kind: "reopen"})
	t.Logf("reopen: %v", err)
	t.Logf("before: last=%q how=%q", beforeTop, beforeHow)
	t.Logf("after:  last=%q how=%q", e.s.st.LastDecision("dk-r5rh0001"), closedHowOf(e, "dk-r5rh0001"))
	r4Dump(t, e, "dk-r5rh0001")
	if err != nil && e.s.st.LastDecision("dk-r5rh0001") != beforeTop {
		t.Errorf("a refused Reopen changed the item: last decision %q -> %q", beforeTop, e.s.st.LastDecision("dk-r5rh0001"))
	}
}

package server

// Tests for the follow-ups in issues #11 and #23.

import (
	"encoding/json"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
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

// confirmAnswer makes an item's answer reach its agent (its receipt came in).
func confirmAnswer(t *testing.T, e *env, id string) {
	t.Helper()
	for _, d := range mustDeliveries(t, e, id) {
		if d.Kind == "answer" && d.Status == "pending" {
			e.s.st.DB.Exec(`UPDATE deliveries SET status='sent', sent_at=? WHERE id=?`, time.Now().Unix(), d.ID)
			if _, err := e.s.st.ConfirmDelivery(d.Nonce); err != nil {
				t.Fatal(err)
			}
		}
	}
	if it, _, _ := e.s.st.GetItem(id); it.Status != "delivered" {
		t.Fatalf("%s: status %s after its answer's receipt", id, it.Status)
	}
}

func deliveriesOf(t *testing.T, e *env, id, kind, status string) []store.Delivery {
	t.Helper()
	var out []store.Delivery
	for _, d := range mustDeliveries(t, e, id) {
		if (kind == "" || d.Kind == kind) && (status == "" || d.Status == status) {
			out = append(out, d)
		}
	}
	return out
}

func closedHowOf(e *env, id string) string {
	it, _, _ := e.s.st.GetItem(id)
	return itemView{Ranked: Ranked{Item: it}, LastAction: e.s.st.LastDecision(id)}.ClosedHow()
}

// #11: the human marks a task they handed back done (they did it
// themselves): the agent, which has the hand-off, is told at once to stop.
// Undoing the done tells it the hand-off stands again.
func TestDoneAfterHandOffTellsTheAgentToStop(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	st.UpsertItem(store.Item{ID: "dk-ho000001", Kind: "human_task", Title: "Restart the router", Project: "w", SessionID: "s", Machine: "box", Source: "cli"})
	if err := e.s.Decide("dk-ho000001", Action{Kind: "handoff"}); err != nil {
		t.Fatal(err)
	}
	confirmAnswer(t, e, "dk-ho000001")
	if err := e.s.Decide("dk-ho000001", Action{Kind: "done", Text: "did it from my phone"}); err != nil {
		t.Fatal(err)
	}
	told := deliveriesOf(t, e, "dk-ho000001", "done", "pending")
	if len(told) != 1 || told[0].LiveOnly || told[0].Quiet || !strings.Contains(told[0].Text, "done it themselves") ||
		!strings.Contains(told[0].Text, "Stop working on it") || !strings.Contains(told[0].Text, "did it from my phone") {
		t.Fatalf("after Done on a delivered hand-off, the agent is told %+v", told)
	}
	// It goes out, then the human takes the Done back.
	e.s.st.DB.Exec(`UPDATE deliveries SET status='sent' WHERE id=?`, told[0].ID)
	if err := e.s.Decide("dk-ho000001", Action{Kind: "undo"}); err != nil {
		t.Fatal(err)
	}
	if it, _, _ := st.GetItem("dk-ho000001"); it.Status != "delivered" {
		t.Fatalf("after undo: status %s", it.Status)
	}
	again := deliveriesOf(t, e, "dk-ho000001", "note", "pending")
	if len(again) != 1 || !strings.Contains(again[0].Text, "handed back to you after all") {
		t.Fatalf("after undoing the Done, the agent is told %+v", again)
	}

	// Dismiss instead: it isn't wanted.
	st.UpsertItem(store.Item{ID: "dk-ho000002", Kind: "issue", Title: "Disk is 95% full", Project: "w", SessionID: "s", Machine: "box", Source: "cli"})
	e.s.Decide("dk-ho000002", Action{Kind: "handoff"})
	confirmAnswer(t, e, "dk-ho000002")
	if err := e.s.Decide("dk-ho000002", Action{Kind: "dismiss"}); err != nil {
		t.Fatal(err)
	}
	if told := deliveriesOf(t, e, "dk-ho000002", "done", "pending"); len(told) != 1 || !strings.Contains(told[0].Text, "don't want it done") {
		t.Fatalf("after Dismiss on a delivered hand-off, the agent is told %+v", told)
	}
	// Undoing the dismissal before it goes out withdraws it.
	e.s.Decide("dk-ho000002", Action{Kind: "undo"})
	if told := deliveriesOf(t, e, "dk-ho000002", "done", ""); len(told) != 0 {
		t.Fatalf("an undone dismissal still tells the agent: %+v", told)
	}

	// Any other answer the agent has: nothing more to say (stash_test.go).
	st.UpsertItem(store.Item{ID: "dk-ho000003", Kind: "ask", Title: "which?", Project: "w", SessionID: "s", Machine: "box", Source: "cli", Options: []string{"a", "b"}})
	e.s.Decide("dk-ho000003", Action{Kind: "choose", Option: 0})
	confirmAnswer(t, e, "dk-ho000003")
	e.s.Decide("dk-ho000003", Action{Kind: "done"})
	if ds := mustDeliveries(t, e, "dk-ho000003"); len(ds) != 1 {
		t.Fatalf("Done after a delivered choice sent the agent more: %+v", ds)
	}
}

// #11: a hand-off still on its way when the human closes the item is
// withdrawn (undoing the close sends it after all); a choice or approval
// still goes out, since the human's answer stands.
func TestCloseWithdrawsAHandOffNotYetSent(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	st.PatchSession("s-ended", store.SessionPatch{State: store.Str("ended"), Machine: store.Str("box")})
	st.UpsertItem(store.Item{ID: "dk-hw000001", Kind: "human_task", Title: "Restart the router", Project: "w", SessionID: "s-ended", Machine: "box", Source: "cli"})
	e.s.Decide("dk-hw000001", Action{Kind: "handoff"})
	if err := e.s.Decide("dk-hw000001", Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	due, _ := st.DueDeliveries()
	for _, d := range due {
		if d.ItemID == "dk-hw000001" {
			t.Fatalf("closed before it went out, the hand-off is still due: %+v", d)
		}
	}
	if ds := mustDeliveries(t, e, "dk-hw000001"); len(ds) != 1 || ds[0].Status != "dropped" {
		t.Fatalf("deliveries after the close: %+v (want the hand-off withdrawn, nothing new)", ds)
	}
	if err := e.s.Decide("dk-hw000001", Action{Kind: "undo"}); err != nil {
		t.Fatal(err)
	}
	if it, _, _ := st.GetItem("dk-hw000001"); it.Status != "answered" {
		t.Fatalf("after undoing the close: status %s", it.Status)
	}
	if ds := deliveriesOf(t, e, "dk-hw000001", "answer", "pending"); len(ds) != 1 || !strings.Contains(ds[0].Text, handOffMark) {
		t.Fatalf("after undoing the close, the hand-off isn't on its way again: %+v", mustDeliveries(t, e, "dk-hw000001"))
	}

	st.UpsertItem(store.Item{ID: "dk-hw000002", Kind: "ask", Title: "which GPU?", Project: "w", SessionID: "s-ended", Machine: "box", Source: "cli", Options: []string{"A100", "H100"}})
	e.s.Decide("dk-hw000002", Action{Kind: "choose", Option: 0})
	e.s.Decide("dk-hw000002", Action{Kind: "done"})
	if ds := deliveriesOf(t, e, "dk-hw000002", "answer", "pending"); len(ds) != 1 {
		t.Fatalf("a choice closed before it went out no longer goes: %+v", mustDeliveries(t, e, "dk-hw000002"))
	}
}

// #11: the agent closing an item (from any session) withdraws an answer
// still on its way, so it can't resume a finished session with it.
func TestAgentCloseWithdrawsAPendingAnswer(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	st.PatchSession("s-ended", store.SessionPatch{State: store.Str("ended")})
	st.UpsertItem(store.Item{ID: "dk-aw000001", Kind: "ask", Title: "which GPU?", Project: "w", SessionID: "s-ended", Machine: "box", Source: "cli", Options: []string{"A100", "H100"}})
	e.s.Decide("dk-aw000001", Action{Kind: "choose", Option: 0})
	e.send(t, record.Record{Event: "cli.done", SessionID: "s-other", Done: &record.Done{ItemID: "dk-aw000001", Note: "picked one myself"}}, ingest.Options{})
	if it, _, _ := st.GetItem("dk-aw000001"); it.Status != "done" {
		t.Fatalf("status %s", it.Status)
	}
	due, _ := st.DueDeliveries()
	for _, d := range due {
		if d.ItemID == "dk-aw000001" {
			t.Fatalf("closed by the agent, the answer is still due: %+v", d)
		}
	}
}

// #11: the agent's done note on an item the human already marked done is
// kept and shown; a second note on one the agent closed itself isn't.
func TestAgentNoteAfterHumanDoneIsKept(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	st.UpsertItem(store.Item{ID: "dk-an000001", Kind: "human_task", Title: "Restart the router", Project: "w", SessionID: "s", Machine: "box", Source: "cli"})
	e.s.Decide("dk-an000001", Action{Kind: "handoff"})
	confirmAnswer(t, e, "dk-an000001")
	e.s.Decide("dk-an000001", Action{Kind: "done", Text: "did it myself"})
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: "dk-an000001", Note: "stopped; I hadn't changed anything"}}, ingest.Options{})
	got := closedHowOf(e, "dk-an000001")
	if !strings.Contains(got, "You marked it done: did it myself") || !strings.Contains(got, "stopped; I hadn't changed anything") {
		t.Fatalf("ClosedHow = %q: want the human's done and the agent's note", got)
	}
	if hits, _ := st.Search("hadn't changed", 5); len(hits) != 1 {
		t.Errorf("searching the agent's note finds %d items", len(hits))
	}
	// Reopening it clears the note with the close.
	e.s.Decide("dk-an000001", Action{Kind: "reopen"})
	if it, _, _ := st.GetItem("dk-an000001"); it.AgentNote != "" {
		t.Errorf("after reopening, the agent's note stays: %q", it.AgentNote)
	}

	e.file(t, "s", record.Item{ID: "dk-an000002", Kind: "issue", Title: "disk full", Project: "w"})
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: "dk-an000002", Note: "cleared /tmp"}}, ingest.Options{})
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: "dk-an000002", Note: "and the logs"}}, ingest.Options{})
	if got := closedHowOf(e, "dk-an000002"); got != "The agent closed it: cleared /tmp" {
		t.Fatalf("ClosedHow = %q for an item the agent closed itself", got)
	}
}

// #11: done --key with no project (outside any repository) closes the
// delivered item with that key filed from the same folder, by the filing
// session or by that work resumed (or cleared) under a new id; never a
// running session's, another folder's, or one of two that match.
func TestDoneByKeyWithoutProjectDelivered(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	fileIn := func(sid, cwd, id, project, key string) {
		t.Helper()
		e.send(t, record.Record{Event: "cli.file", SessionID: sid, Cwd: cwd, Item: &record.Item{ID: id, Kind: "ask", Title: key + "?", Project: project, Key: key, Options: []string{"yes", "no"}}}, ingest.Options{})
		e.s.Decide(id, Action{Kind: "choose", Option: 0})
		confirmAnswer(t, e, id)
	}
	done := func(sid, cwd, key string) {
		t.Helper()
		e.send(t, record.Record{Event: "cli.done", SessionID: sid, Cwd: cwd, Done: &record.Done{Key: key}}, ingest.Options{})
	}
	want := func(id, status string) {
		t.Helper()
		if it, _, _ := st.GetItem(id); it.Status != status {
			t.Errorf("%s: status %s, want %s", id, it.Status, status)
		}
	}
	st.PatchSession("s-old", store.SessionPatch{State: store.Str("ended"), Machine: store.Str("box")})
	st.PatchSession("s-live", store.SessionPatch{State: store.Str("idle"), Machine: store.Str("box")})

	fileIn("s-old", "/home/u", "dk-dk000001", "clok", "deploy") // the filing session closes it
	done("s-old", "/home/u", "deploy")
	want("dk-dk000001", "done")

	fileIn("s-old", "/home/u", "dk-dk000002", "clok", "migrate") // resumed under a new id
	done("s-resumed", "/elsewhere", "migrate")
	want("dk-dk000002", "delivered") // not from another folder
	done("s-resumed", "/home/u", "migrate")
	want("dk-dk000002", "done")

	fileIn("s-live", "/home/u", "dk-dk000003", "clok", "build") // its session still runs: its own
	done("s-other", "/home/u", "build")
	want("dk-dk000003", "delivered")

	fileIn("s-old", "/home/u", "dk-dk0000pa", "pa", "ci") // two match: can't tell which
	fileIn("s-old", "/home/u", "dk-dk0000pb", "pb", "ci")
	done("s-new", "/home/u", "ci")
	want("dk-dk0000pa", "delivered")
	want("dk-dk0000pb", "delivered")
}

// #11: stash an item waiting on its agent, then the agent closes it: the
// page shows the agent's close and note, not "You stashed it".
func TestStashThenAgentCloseShowsTheNote(t *testing.T) {
	e := newEnv(t, "")
	e.file(t, "s", record.Item{ID: "dk-sa000001", Kind: "ask", Title: "which GPU?", Project: "w", Options: []string{"A100", "H100"}})
	e.s.Decide("dk-sa000001", Action{Kind: "choose", Option: 0})
	confirmAnswer(t, e, "dk-sa000001")
	if err := e.s.Decide("dk-sa000001", Action{Kind: "stash"}); err != nil {
		t.Fatal(err)
	}
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: "dk-sa000001", Note: "booked the A100 for Friday"}}, ingest.Options{})
	if got := closedHowOf(e, "dk-sa000001"); got != "You chose “A100”; the agent closed it: booked the A100 for Friday" {
		t.Fatalf("ClosedHow = %q", got)
	}
	// A stash that closed an open item is still the human's.
	e.file(t, "s", record.Item{ID: "dk-sa000002", Kind: "review", Title: "results", Project: "w"})
	e.s.Decide("dk-sa000002", Action{Kind: "stash"})
	if got := closedHowOf(e, "dk-sa000002"); got != "You stashed it" {
		t.Fatalf("ClosedHow = %q", got)
	}
}

// #11: the note typed with a choice, an approval or a decline shows with it.
func TestAnsweredShowsTheNote(t *testing.T) {
	for a, want := range map[string]string{
		"Approved. after 5pm only":                "You approved it, with the note “after 5pm only”",
		"Declined: don't do this. after 5pm only": "You declined it, with the note “after 5pm only”",
		"Chose: A100. after 5pm only":             "You chose “A100”, with the note “after 5pm only”",
		"Chose: A100.":                            "You chose “A100”",
		"Approved.":                               "You approved it",
	} {
		v := itemView{Ranked: Ranked{Item: store.Item{Status: "done", Answer: a, Options: []string{"A100", "H100"}}}, LastAction: "approve"}
		if got := v.ClosedHow(); got != want {
			t.Errorf("answer %q: ClosedHow = %q, want %q", a, got, want)
		}
	}
}

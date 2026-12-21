package server

// Tests for the follow-ups in issues #11 and #23.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/agentctx"
	"github.com/blobspire/docket/internal/cli"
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

// #23: after the clock goes back, pruning keeps the backups written since
// (the newest content), and leaves the ones dated later alone until the
// clock passes them.
func TestBackupPruneAfterClockGoesBack(t *testing.T) {
	dir := t.TempDir()
	write := func(d string) string {
		p := filepath.Join(dir, "docket-"+d+".db.gz")
		os.WriteFile(p, []byte("x"), 0o600)
		return p
	}
	for _, d := range []string{"2026-12-19", "2026-12-20", "2026-12-21"} {
		write(d)
	}
	for _, d := range []string{"2026-12-10", "2026-12-11", "2026-12-12", "2026-12-13"} {
		pruneBackups(dir, 3, write(d))
	}
	names, _ := filepath.Glob(filepath.Join(dir, "*"))
	var got []string
	for _, n := range names {
		got = append(got, filepath.Base(n))
	}
	want := []string{"docket-2026-12-11.db.gz", "docket-2026-12-12.db.gz", "docket-2026-12-13.db.gz", "docket-2026-12-19.db.gz", "docket-2026-12-20.db.gz", "docket-2026-12-21.db.gz"}
	if !slices.Equal(got, want) {
		t.Fatalf("after the clock went back: %v, want %v", got, want)
	}
}

// #23: the ideas tick stops an ended idea's idle session, never one waiting
// on a permission prompt (resumed for a question, say) or busy.
func TestIdeaTickStopsOnlyIdleSessions(t *testing.T) {
	e := newEnv(t, "")
	e.s.startFn = func(context.Context, Machine, string, []string) error { return nil }
	ended := time.Now().Add(-3 * time.Hour).Unix()
	for _, state := range []string{"waiting", "busy", "idle"} {
		id := "idea-tick" + state
		e.s.st.AddIdea(store.Idea{ID: id, Project: "p", Title: "x", Status: store.IdeaBuilt, Machine: "box", SessionName: id, SessionID: "s-" + id, EndedAt: ended})
		e.s.st.PatchSession("s-"+id, store.SessionPatch{Machine: store.Str("box"), State: store.Str(state), Idea: store.Str(id), HasPlugin: store.Bool(true)})
	}
	e.s.watchIdeas(e.ctx)
	for state, stopped := range map[string]bool{"waiting": false, "busy": false, "idle": true} {
		if i, _, _ := e.s.st.GetIdea("idea-tick" + state); (i.StoppedAt != 0) != stopped {
			t.Errorf("a %s session: stopped %v, want %v", state, i.StoppedAt != 0, stopped)
		}
	}
}

// #23: a session without docket's hooks can never confirm a delivery, so it
// isn't resumed (or typed into) again for the same one.
func TestNoRetryForAHooklessSession(t *testing.T) {
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\necho \"$@\" >> "+calls+"\ncat >/dev/null\nexit 0\n"), 0o755)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "desk"
mode = "pull"
ssh = "desk.invalid"
`)
	e.s.st.PatchSession("hookless-1", store.SessionPatch{Machine: store.Str("desk"), Cwd: store.Str("/w"), State: store.Str("ended"), Kind: store.Str("interactive")})
	e.s.add(store.Delivery{ID: "01FOLLOWDLV1", ItemID: "dk-x", Machine: "desk", SessionID: "hookless-1", Nonce: "nfol1", Text: "[docket dk-x #nfol1] answer", Kind: "answer"})
	for i := 0; i < 5; i++ {
		e.s.deliverAll(e.ctx)
		time.Sleep(50 * time.Millisecond)
		// The resumed run finishes (no hooks: no receipt), and 10 minutes pass.
		e.s.st.PatchSession("hookless-1", store.SessionPatch{State: store.Str("ended")})
		e.s.st.DB.Exec(`UPDATE deliveries SET sent_at=sent_at-600 WHERE id='01FOLLOWDLV1'`)
	}
	b, _ := os.ReadFile(calls)
	if n := strings.Count(string(b), "resume"); n != 1 {
		t.Fatalf("the answer resumed the hook-less session %d times, want once", n)
	}
	d := deliveriesOf(t, e, "dk-x", "answer", "sent")
	if len(d) != 1 {
		t.Fatalf("deliveries %+v", mustDeliveries(t, e, "dk-x"))
	}
	v := itemView{Ranked: Ranked{Session: store.Session{ID: "hookless-1"}}, Delivery: d[0]}
	if note, stuck := v.DeliveryNote(); stuck || !strings.Contains(note, "no docket hooks") {
		t.Errorf("its note: %q (stuck %v)", note, stuck)
	}
}

// #23: docket done on a progress entry says there's nothing to close, and
// search finds the entry by its next step.
func TestProgressDoneAndSearch(t *testing.T) {
	e := newEnv(t, "")
	agent := getenv(map[string]string{"DOCKET_SESSION": "sess-p", "DOCKET_LEAD": ""})
	var out bytes.Buffer
	if err := cli.File("progress", []string{"Finished the parser", "--project", "p", "--new-project", "x", "--next", "zebrafish migration"}, &out, agent); err != nil {
		t.Fatal(err)
	}
	id := regexp.MustCompile(`dk-[a-z0-9]+`).FindString(out.String())
	if err := e.s.pull(e.ctx, e.m); err != nil {
		t.Fatal(err)
	}
	ingest.Process(e.s.st, 100)
	out.Reset()
	if err := cli.Done([]string{id}, &out, agent); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); strings.Contains(got, "marked") || !strings.Contains(got, "nothing to close") {
		t.Errorf("docket done on a progress entry printed %q", got)
	}
	if hits, _ := e.s.st.Search("zebrafish", 10); len(hits) != 1 || hits[0].ID != id {
		t.Errorf("searching its next step finds %v", hits)
	}
}

var keySeq int

// sendAt sends a record through ingest stamped ts, from machine box.
func sendAt(t *testing.T, e *env, r record.Record, ts time.Time) {
	t.Helper()
	keySeq++
	r.V, r.ID, r.Machine = 1, fmt.Sprintf("01FOLLOWKEY%015d", keySeq), "box"
	r.TS = ts.UTC().Format(time.RFC3339Nano)
	b, _ := json.Marshal(r)
	if _, err := e.s.st.IngestBatch("box", []store.RawEvent{{ID: r.ID, TS: r.TS, Event: r.Event, SessionID: r.SessionID, Body: b}}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.ProcessWith(e.s.st, 50, e.s.ingestOptions()); err != nil {
		t.Fatal(err)
	}
}

func machineContext(t *testing.T, e *env) agentctx.Context {
	t.Helper()
	data, err := e.s.ContextFor("box")
	if err != nil {
		t.Fatal(err)
	}
	var c agentctx.Context
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// #23: docket done --key hides, in docket list, the item the server
// closes: with two filed in the same second (either order), and when the
// session's delivered item with the key goes before another's open one.
func TestKeyTargetMatchesTheServer(t *testing.T) {
	statusOf := func(e *env, id string) string { it, _, _ := e.s.st.GetItem(id); return it.Status }
	for _, order := range [][2]string{{"dk-aaaaaaa1", "dk-bbbbbbb2"}, {"dk-bbbbbbb2", "dk-aaaaaaa1"}} {
		e := newEnv(t, "")
		e.s.st.EnsureProject("pa", "")
		e.s.st.EnsureProject("pb", "")
		at := time.Now().Truncate(time.Second)
		proj := map[string]string{"dk-aaaaaaa1": "pa", "dk-bbbbbbb2": "pb"}
		for _, id := range order {
			sendAt(t, e, record.Record{Event: "cli.file", SessionID: "s1", Item: &record.Item{ID: id, Kind: "ask", Title: id, Project: proj[id], Explicit: true, Key: "ci"}}, at)
		}
		local, ok := machineContext(t, e).KeyTarget("ci", "zzz", false, "s1")
		sendAt(t, e, record.Record{Event: "cli.done", SessionID: "s1", Done: &record.Done{Key: "ci", Project: "zzz"}}, at.Add(time.Second))
		if !ok || statusOf(e, local.ID) != "done" {
			t.Errorf("filed in order %v: docket list hides %q, but the server left it %s", order, local.ID, statusOf(e, local.ID))
		}
	}

	e := newEnv(t, "")
	e.s.st.EnsureProject("pa", "")
	e.s.st.EnsureProject("pb", "")
	now := time.Now()
	sendAt(t, e, record.Record{Event: "cli.file", SessionID: "s1", Item: &record.Item{ID: "dk-mine0001", Kind: "ask", Title: "mine", Project: "pa", Explicit: true, Key: "ci", Options: []string{"y", "n"}}}, now.Add(-time.Hour))
	e.s.Decide("dk-mine0001", Action{Kind: "choose", Option: 0})
	confirmAnswer(t, e, "dk-mine0001")
	sendAt(t, e, record.Record{Event: "cli.file", SessionID: "s2", Item: &record.Item{ID: "dk-other001", Kind: "ask", Title: "other", Project: "pb", Explicit: true, Key: "ci"}}, now.Add(-time.Minute))
	c := machineContext(t, e)
	for _, tc := range []struct {
		project  string
		explicit bool
	}{{"pa", false}, {"", false}, {"pa", true}} {
		local, ok := c.KeyTarget("ci", tc.project, tc.explicit, "s1")
		if !ok || local.ID != "dk-mine0001" {
			t.Errorf("done --key ci (project %q, explicit %v) from s1: KeyTarget %q %v, want its own delivered dk-mine0001", tc.project, tc.explicit, local.ID, ok)
		}
	}
	sendAt(t, e, record.Record{Event: "cli.done", SessionID: "s1", Done: &record.Done{Key: "ci", Project: "pa"}}, now)
	if m, o := statusOf(e, "dk-mine0001"), statusOf(e, "dk-other001"); m != "done" || o != "open" {
		t.Fatalf("server: mine %s, other %s", m, o)
	}
}

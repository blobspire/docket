package server

// Review round 3 of PR #42: each test failed before its fix.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/agentctx"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

func round3DeskEnv(t *testing.T, extra string) (*env, string) {
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\necho \"ARGS: $@\" >> "+calls+"\necho \"STDIN: $(cat)\" >> "+calls+"\nexit 0\n"), 0o755)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	e := newEnv(t, `person = "Cole"
`+extra+`
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "desk"
mode = "pull"
ssh = "desk.invalid"
`)
	return e, calls
}

// R3-1a: [resume] ended = false. The hand-off is in the deliverer's hand
// for an ended session (it goes to the session's mailbox, for its
// SessionStart hook to find when Cole reopens it). Cole presses Done
// meanwhile. markSent queues the stop; the new deliverOne check drops it
// because the session has ended. When the session is reopened, its hook
// hands it the hand-off, and no stop ever follows.
func TestRound3StopDroppedButHandOffWaitsInMailbox(t *testing.T) {
	e, calls := round3DeskEnv(t, "[resume]\nended = false\n")
	e.s.st.PatchSession("s-d", store.SessionPatch{Machine: store.Str("desk"), Cwd: store.Str("/w"), State: store.Str("ended"), HasPlugin: store.Bool(true), Kind: store.Str("interactive")})
	id := "dk-r3mb0001"
	round2HandOff(t, e, id, "s-d", "desk")
	inHand := deliveriesOf(t, e, id, "answer", "pending")[0]
	// Done while the deliverer has it in hand: it withdraws it (not reached,
	// no stop), and the send goes ahead into the mailbox.
	mailboxTrying = func() {
		if err := e.s.Decide(id, Action{Kind: "done"}); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { mailboxTrying = nil })
	m, _ := e.s.cfg.Machine("desk")
	sess, _, _ := e.s.st.GetSession("s-d")
	e.s.resume(e.ctx, m, sess, inHand)
	mailboxTrying = nil
	b, _ := os.ReadFile(calls)
	if !strings.Contains(string(b), "mailbox") || !strings.Contains(string(b), "Handed back to you") {
		t.Fatalf("the in-hand hand-off didn't go to the mailbox:\n%s", b)
	}
	if n := len(deliveriesOf(t, e, id, "done", "pending")); n != 1 {
		t.Fatalf("markSent queued %d stops", n)
	}
	os.WriteFile(calls, nil, 0o644)
	e.s.deliverAll(e.ctx)
	b, _ = os.ReadFile(calls)
	t.Logf("calls for the stop:\n%s", b)
	for _, d := range deliveriesOf(t, e, id, "", "") {
		t.Logf("delivery kind=%s status=%s err=%q", d.Kind, d.Status, d.Error)
	}
	if len(deliveriesOf(t, e, id, "done", "dropped")) == 1 {
		t.Errorf("the stop was dropped (session ended), but the hand-off it stops sits unread in that session's mailbox")
	}
}

// R3-1b: same root, OpenCode (neverWoken): its answers wait in the mailbox
// for its next run. Hand-off sent there (unconfirmed), Cole closes: no stop
// (closeHandOff: session ended), and any stop queued is dropped.
func TestRound3OpenCodeHandOffNoStop(t *testing.T) {
	e, calls := round3DeskEnv(t, "")
	e.s.st.PatchSession("s-o", store.SessionPatch{Machine: store.Str("desk"), Cwd: store.Str("/w"), State: store.Str("ended"), HasPlugin: store.Bool(true), Kind: store.Str("interactive"), Agent: store.Str("opencode")})
	id := "dk-r3oc0001"
	round2HandOff(t, e, id, "s-o", "desk")
	e.s.deliverAll(e.ctx)
	b, _ := os.ReadFile(calls)
	if !strings.Contains(string(b), "mailbox") {
		t.Fatalf("not mailboxed:\n%s", b)
	}
	if err := e.s.Decide(id, Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	e.s.deliverAll(e.ctx)
	for _, d := range deliveriesOf(t, e, id, "", "") {
		t.Logf("delivery kind=%s status=%s err=%q", d.Kind, d.Status, d.Error)
	}
	if n := len(deliveriesOf(t, e, id, "done", "sent")); n == 0 {
		t.Errorf("OpenCode session will read the hand-off at its next run, and no stop follows it")
	}
}

// R3-2: the agent closes without a note after Cole's Done (docket done
// <id>, --why is optional): nothing records it, so Undo isn't refused and
// puts the item back to wait on an agent that's finished.
func TestRound3UndoAfterAgentClosedWithoutNote(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id := "dk-r3un0001"
	round2HandOff(t, e, id, "s", "box")
	confirmAnswer(t, e, id)
	e.s.Decide(id, Action{Kind: "done"})
	for _, d := range deliveriesOf(t, e, id, "done", "pending") {
		e.s.st.DeliverySent(d.ID, "mailbox")
	}
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: id}}, ingest.Options{})
	err := e.s.Decide(id, Action{Kind: "undo"})
	it, _, _ := e.s.st.GetItem(id)
	t.Logf("undo err=%v status=%s notes=%d", err, it.Status, len(deliveriesOf(t, e, id, "note", "")))
	if err == nil && it.Status != "done" {
		t.Errorf("undo after the agent closed it (no note) put it back to %s, waiting on the agent", it.Status)
	}
}

// R3-3: Cole dismisses a delivered hand-off, the agent closes it with a
// note, Cole presses Reopen: the item opens anew (st.Reopen) but the agent
// isn't told (the message is only for status done).
func TestRound3ReopenDismissedAfterAgentNote(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id := "dk-r3ro0001"
	round2HandOff(t, e, id, "s", "box")
	confirmAnswer(t, e, id)
	e.s.Decide(id, Action{Kind: "dismiss"})
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: id, Note: "already did half"}}, ingest.Options{})
	if it, _, _ := e.s.st.GetItem(id); it.AgentNote == "" {
		t.Fatalf("no agent note")
	}
	told := func(id string) bool {
		for _, d := range deliveriesOf(t, e, id, "note", "") {
			if strings.Contains(d.Text, "reopened") {
				return true
			}
		}
		return false
	}
	if err := e.s.Decide(id, Action{Kind: "reopen"}); err != nil {
		t.Fatal(err)
	}
	if it, _, _ := e.s.st.GetItem(id); it.Status != "open" || !told(id) || it.AgentNote != "" || it.AgentClosedAt != 0 {
		t.Errorf("reopened after the agent closed it: status %s, told %v, note %q", it.Status, told(id), it.AgentNote)
	}
	// The same with Done.
	id2 := "dk-r3ro0002"
	round2HandOff(t, e, id2, "s", "box")
	confirmAnswer(t, e, id2)
	e.s.Decide(id2, Action{Kind: "done"})
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: id2, Note: "already did half"}}, ingest.Options{})
	e.s.Decide(id2, Action{Kind: "reopen"})
	if it, _, _ := e.s.st.GetItem(id2); it.Status != "open" || !told(id2) {
		t.Errorf("Done: reopened after the agent closed it: status %s, told %v", it.Status, told(id2))
	}
}

// Probe: the in-hand race for a live session: Done, receipt, markSent,
// stop goes out once; then Cole's Undo: "took that back".
func TestRound3RaceDoneReceiptMarkSentUndo(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id := "dk-r3rc0001"
	round2HandOff(t, e, id, "s", "box")
	inHand := deliveriesOf(t, e, id, "answer", "pending")[0]
	e.s.Decide(id, Action{Kind: "done", Text: "did it"})
	e.s.st.ConfirmDelivery(inHand.Nonce)
	e.s.markSent(inHand, "mailbox")
	stops := deliveriesOf(t, e, id, "done", "")
	if len(stops) != 1 || !strings.Contains(stops[0].Text, "did it") {
		t.Fatalf("stops %+v", stops)
	}
	// Undo before the stop went out (still pending): it's withdrawn.
	if err := e.s.Decide(id, Action{Kind: "undo"}); err != nil {
		t.Fatal(err)
	}
	it, _, _ := e.s.st.GetItem(id)
	t.Logf("after undo: status %s; deliveries:", it.Status)
	for _, d := range mustDeliveries(t, e, id) {
		t.Logf("  kind=%s status=%s text=%.60q", d.Kind, d.Status, d.Text)
	}
	if n := len(deliveriesOf(t, e, id, "done", "pending")); n != 0 {
		t.Errorf("Undo left the stop markSent queued pending (%d): the agent is told to stop a hand-off that stands again", n)
	}
}

// Probe: retry of a closed item's answer is skipped every pass, forever
// (status stays sent, attempts don't grow). And after Undo of the close the
// retry resumes.
func TestRound3RetrySkipThenUndo(t *testing.T) {
	e, calls := round3DeskEnv(t, "")
	e.s.st.PatchSession("s-d", store.SessionPatch{Machine: store.Str("desk"), Cwd: store.Str("/w"), State: store.Str("idle"), HasPlugin: store.Bool(true), Tmux: store.Str("%1"), Kind: store.Str("interactive")})
	id := "dk-r3rs0001"
	round2HandOff(t, e, id, "s-d", "desk")
	e.s.deliverAll(e.ctx)
	e.s.Decide(id, Action{Kind: "done"})
	e.s.deliverAll(e.ctx)
	e.s.st.DB.Exec(`UPDATE deliveries SET sent_at=sent_at-600 WHERE item_id=? AND kind='answer'`, id)
	for i := 0; i < 3; i++ {
		e.s.deliverAll(e.ctx)
	}
	a := deliveriesOf(t, e, id, "answer", "")[0]
	t.Logf("answer after skipped retries: status %s attempts %d", a.Status, a.Attempts)
	// Undo the Done (the stop was sent): the hand-off stands; "took that back" queued.
	if err := e.s.Decide(id, Action{Kind: "undo"}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(calls, nil, 0o644)
	e.s.deliverAll(e.ctx)
	b, _ := os.ReadFile(calls)
	t.Logf("calls after undo:\n%s", b)
	// The stop was sent but not confirmed; age it: is it retried (typed into tmux) after the undo?
	e.s.st.DB.Exec(`UPDATE deliveries SET sent_at=sent_at-600 WHERE item_id=? AND kind='done'`, id)
	os.WriteFile(calls, nil, 0o644)
	e.s.deliverAll(e.ctx)
	b, _ = os.ReadFile(calls)
	t.Logf("calls after aging the stop:\n%s", b)
	if strings.Contains(string(b), handedBack) {
		t.Errorf("after Undo restored the hand-off, the deliverer re-sent its stop (retry)")
	}
}

// R3-4: Reopen of a stashed item that the stash closed (or a Remove closed),
// after its agent closed it too with a note: reopen's peel loop undoes the
// stash/unstash first, and the new undo refusal (top == ClosingDecision)
// refuses it, so Reopen fails with "reopen it if there's more to do".
func TestRound3ReopenAfterStashCloseAndAgentNote(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	// (a) An open task Cole stashed (the stash closes it), then the agent closed it with a note.
	id := "dk-r3sc0001"
	e.file(t, "s", record.Item{ID: id, Kind: "human_task", Title: "restart the box", Project: "w"})
	if err := e.s.Decide(id, Action{Kind: "stash"}); err != nil {
		t.Fatal(err)
	}
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: id, Note: "restarted it myself"}}, ingest.Options{})
	it, _, _ := e.s.st.GetItem(id)
	t.Logf("(a) status %s stashed %v agent note %q", it.Status, it.StashedAt > 0, it.AgentNote)
	if err := e.s.Decide(id, Action{Kind: "reopen"}); err != nil {
		t.Errorf("(a) Reopen of a stash-closed item the agent closed too: %v", err)
	}
	it, _, _ = e.s.st.GetItem(id)
	t.Logf("(a) after reopen: status %s", it.Status)

	// (b) A delivered hand-off Cole stashed (kept), then Removed (closes it as Done), then the agent closed it with a note.
	id = "dk-r3sc0002"
	round2HandOff(t, e, id, "s", "box")
	confirmAnswer(t, e, id)
	e.s.Decide(id, Action{Kind: "stash"})
	if err := e.s.Decide(id, Action{Kind: "unstash"}); err != nil {
		t.Fatal(err)
	}
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: id, Note: "had done it already"}}, ingest.Options{})
	it, _, _ = e.s.st.GetItem(id)
	t.Logf("(b) status %s agent note %q", it.Status, it.AgentNote)
	if err := e.s.Decide(id, Action{Kind: "reopen"}); err != nil {
		t.Errorf("(b) Reopen of a Removed hand-off the agent closed too: %v", err)
	}
}

// Probe: render the sheet banners for the states this round touches.
func TestRound3RenderSheets(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	// Answered, then the agent closed it without a note.
	e.file(t, "s", record.Item{ID: "dk-r3sh0001", Kind: "ask", Title: "which GPU?", Project: "w", Options: []string{"A100", "H100"}})
	e.s.Decide("dk-r3sh0001", Action{Kind: "choose", Option: 0, Text: "cheap one"})
	confirmAnswer(t, e, "dk-r3sh0001")
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: "dk-r3sh0001"}}, ingest.Options{})
	t.Logf("answered, agent closed (no note): %s", bannerOf(t, e, "dk-r3sh0001"))
	// Hand-off, Cole Done with a note, agent closed with a note.
	round2HandOff(t, e, "dk-r3sh0002", "s", "box")
	confirmAnswer(t, e, "dk-r3sh0002")
	e.s.Decide("dk-r3sh0002", Action{Kind: "done", Text: "did it at lunch"})
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: "dk-r3sh0002", Note: "I had restarted it too"}}, ingest.Options{})
	t.Logf("hand-off, Cole done + agent note: %s", bannerOf(t, e, "dk-r3sh0002"))
	err := e.s.Decide("dk-r3sh0002", Action{Kind: "undo"})
	t.Logf("undo refused: %v", err)
	e.s.Decide("dk-r3sh0002", Action{Kind: "reopen"})
	t.Logf("after Reopen (anew): %s", bannerOf(t, e, "dk-r3sh0002"))
	// Hand-off answered, the agent closed it (no note) before it went out.
	round2HandOff(t, e, "dk-r3sh0003", "s", "box")
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: "dk-r3sh0003"}}, ingest.Options{})
	t.Logf("hand-off, agent closed before it went out: %s", bannerOf(t, e, "dk-r3sh0003"))
	// Approved, stashed (kept), agent closed without a note.
	e.file(t, "s", record.Item{ID: "dk-r3sh0004", Kind: "approval", Title: "deploy?", Project: "w"})
	e.s.Decide("dk-r3sh0004", Action{Kind: "approve"})
	confirmAnswer(t, e, "dk-r3sh0004")
	e.s.Decide("dk-r3sh0004", Action{Kind: "stash"})
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: "dk-r3sh0004"}}, ingest.Options{})
	t.Logf("approved, stashed, agent closed: %s", bannerOf(t, e, "dk-r3sh0004"))
}

// R3-5: docket list (Merged) after re-filing a key in the project it was
// filed in, once Cole moved that item: the server merges the filing into
// the moved item (by its key), but Merged's live() matches by Project only,
// so this machine lists two items (the moved one and a phantom); and after
// docket done --key, the moved one still shows until the next sync.
func TestRound3MergedIgnoresKeyProject(t *testing.T) {
	e := newEnv(t, "")
	for _, p := range []string{"pa", "pb"} {
		e.s.st.EnsureProject(p, "")
	}
	liveSession(e, "s1")
	now := time.Now()
	sendAt(t, e, record.Record{Event: "cli.file", SessionID: "s1", Cwd: "/d", Item: &record.Item{ID: "dk-r3kp0001", Kind: "human_task", Title: "A", Project: "pa", Explicit: true, Key: "ci"}}, now.Add(-2*time.Hour))
	if err := e.s.Decide("dk-r3kp0001", Action{Kind: "reclassify", Project: "pb"}); err != nil {
		t.Fatal(err)
	}
	c := machineContext(t, e) // what this machine has before the re-file syncs
	// The agent re-files in pa (local overlay entry, as cli.File writes it).
	rec := "01ZZZZZZZZZZZZZZZZZZZZZZZZ"
	o := agentctx.Overlay{Filed: []agentctx.Item{{ID: "dk-r3kp0002", Title: "A again", Kind: "human_task", Project: "pa", Key: "ci", SessionID: "s1", CreatedAt: now.Unix(), Record: rec, Seq: 1, ByRecord: true}}}
	sendAt(t, e, record.Record{Event: "cli.file", SessionID: "s1", Cwd: "/d", Item: &record.Item{ID: "dk-r3kp0002", Kind: "human_task", Title: "A again", Project: "pa", Explicit: true, Key: "ci"}}, now)
	if _, ok, _ := e.s.st.GetItem("dk-r3kp0002"); ok {
		t.Fatalf("the server made a second item (expected a merge)")
	}
	it, _, _ := e.s.st.ResolveItem("dk-r3kp0002")
	t.Logf("server: dk-r3kp0002 resolves to %s (project %s)", it.ID, it.Project)
	m := c.Merged(o)
	var ids []string
	for _, x := range m.Open {
		ids = append(ids, x.ID+"@"+x.Project)
	}
	t.Logf("docket list: %v (server: one item, %s@%s)", ids, it.ID, it.Project)
	if len(m.Open) != 1 {
		t.Errorf("docket list shows %d items for one server item", len(m.Open))
	}
	// docket done --key ci --project pa.
	tg, _ := m.KeyTarget("ci", "pa", true, "s1", "/d")
	o.Closed = append(o.Closed, agentctx.Closed{ID: tg.ID, RecordID: "01ZZZZZZZZZZZZZZZZZZZZZZZZZ", At: now.Unix()})
	m2 := c.Merged(o)
	ids = nil
	for _, x := range m2.Open {
		ids = append(ids, x.ID+"@"+x.Project)
	}
	sendAt(t, e, record.Record{Event: "cli.done", SessionID: "s1", Cwd: "/d", Done: &record.Done{Key: "ci", Project: "pa", Explicit: true}}, now)
	it, _, _ = e.s.st.GetItem("dk-r3kp0001")
	t.Logf("after done --key: KeyTarget %s; docket list %v; server status of dk-r3kp0001: %s", tg.ID, ids, it.Status)
	if len(m2.Open) != 0 && it.Status == "done" {
		t.Errorf("after done --key, docket list still shows %v though the server closed it", ids)
	}
}

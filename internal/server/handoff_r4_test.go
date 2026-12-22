package server

// Review round 4 of PR #42 (agent_closed_at, Undo to the agent's close,
// handOffUnread, stop retry).

import (
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

func r4AgentDone(t *testing.T, e *env, sid, id, note string) {
	t.Helper()
	e.send(t, record.Record{Event: "cli.done", SessionID: sid, Done: &record.Done{ItemID: id, Note: note}}, ingest.Options{})
}

func r4Dump(t *testing.T, e *env, id string) {
	t.Helper()
	it, _, _ := e.s.st.GetItem(id)
	t.Logf("%s: status=%s res=%q agent_note=%q agent_closed_at=%d stashed=%v", id, it.Status, it.Resolution, it.AgentNote, it.AgentClosedAt, it.StashedAt > 0)
	for _, d := range mustDeliveries(t, e, id) {
		t.Logf("   delivery kind=%-6s status=%-9s method=%-7s err=%q text=%.70q", d.Kind, d.Status, d.Method, d.Error, d.Text)
	}
}

// P1: the agent closed a keyed task after Cole's Done, then filed the same
// key again (a new open item). Undo of Cole's Done should leave the old
// item closed by the agent (no conflict in that end state), but UndoIf
// first moves it back to "open", which the unique index refuses.
func TestRound4UndoAgentTooRefusedByKeyConflict(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	e.file(t, "s", record.Item{ID: "dk-r4kc0001", Kind: "human_task", Title: "rotate the key", Project: "w", Key: "rot"})
	did, err := e.s.DecideLogged("dk-r4kc0001", Action{Kind: "done", Text: "did it"})
	if err != nil {
		t.Fatal(err)
	}
	r4AgentDone(t, e, "s", "dk-r4kc0001", "rotated it myself")
	e.file(t, "s", record.Item{ID: "dk-r4kc0002", Kind: "human_task", Title: "rotate the key", Project: "w", Key: "rot"})
	if it, ok, _ := e.s.st.GetItem("dk-r4kc0002"); !ok || it.Status != "open" {
		t.Fatalf("re-filing didn't make a new open item: %+v %v", it, ok)
	}
	err = e.s.Decide("dk-r4kc0001", Action{Kind: "undo", Decision: did})
	r4Dump(t, e, "dk-r4kc0001")
	if err != nil {
		t.Errorf("undo of Cole's Done (the agent closed it too; it stays closed by the agent) refused: %v", err)
	}
}

// P2: rollback. 93eb377 writes agent_closed_at; the previous release
// (3ef9775) doesn't know the column, so its undo/reopen leave it set. Cole
// later closes the item again and upgrades: his Undo of the *new* Done is
// read as "the agent closed it too" and leaves it closed, and Reopen tells
// the agent "which you closed".
func TestRound4StaleAgentClosedAtAfterRollback(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id := "dk-r4rb0001"
	e.file(t, "s", record.Item{ID: id, Kind: "human_task", Title: "restart the box", Project: "w"})
	e.s.Decide(id, Action{Kind: "done"})
	r4AgentDone(t, e, "s", id, "") // the agent closes it too, no note
	it, _, _ := e.s.st.GetItem(id)
	if it.AgentClosedAt == 0 {
		t.Fatalf("agent close not recorded")
	}
	// Rollback to 3ef9775: Cole presses Reopen there, which undoes his Done
	// (its UndoIf UPDATE has no agent_note/agent_closed_at). Simulated: the
	// new UndoIf, then the two columns put back as the old binary leaves them.
	saved, savedNote := it.AgentClosedAt, it.AgentNote
	if _, err := e.s.st.UndoIf(id, 0); err != nil {
		t.Fatal(err)
	}
	// (A rollback and an upgrade take a while: the close is from before.)
	e.s.st.DB.Exec(`UPDATE items SET agent_closed_at=?, agent_note=? WHERE id=?`, saved-60, savedNote, id)
	if it, _, _ := e.s.st.GetItem(id); it.Status != "open" {
		t.Fatalf("after the old binary's reopen: %s", it.Status)
	}
	// Upgrade again. Cole marks it done (by mistake), then presses Undo.
	did, err := e.s.DecideLogged(id, Action{Kind: "done"})
	if err != nil {
		t.Fatal(err)
	}
	err = e.s.Decide(id, Action{Kind: "undo", Decision: did})
	r4Dump(t, e, id)
	t.Logf("ClosedHow: %q", closedHowOf(e, id))
	if it, _, _ := e.s.st.GetItem(id); err != nil || it.Status != "open" {
		t.Errorf("Undo of Cole's own Done (the agent's close was from an earlier, already-reopened round): err %v, status %s; want open", err, it.Status)
	}
}

// P2b: same stale column without a rollback? Every way back to an open
// status in the new binary should clear it. Walk: Done, agent close, Undo
// (closedByAgent), Reopen, Done again, Undo -> open.
func TestRound4AgentClosedAtClearedOnEveryReopenPath(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id := "dk-r4cl0001"
	round2HandOff(t, e, id, "s", "box")
	confirmAnswer(t, e, id)
	did, _ := e.s.DecideLogged(id, Action{Kind: "done"})
	r4AgentDone(t, e, "s", id, "finished it")
	if err := e.s.Decide(id, Action{Kind: "undo", Decision: did}); err != nil {
		t.Fatal(err)
	}
	r4Dump(t, e, id)
	if err := e.s.Decide(id, Action{Kind: "reopen"}); err != nil {
		t.Fatal(err)
	}
	r4Dump(t, e, id)
	did, err := e.s.DecideLogged(id, Action{Kind: "done"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.Decide(id, Action{Kind: "undo", Decision: did}); err != nil {
		t.Fatal(err)
	}
	r4Dump(t, e, id)
	if it, _, _ := e.s.st.GetItem(id); it.Status != "open" || it.AgentClosedAt != 0 {
		t.Errorf("status %s agent_closed_at %d", it.Status, it.AgentClosedAt)
	}
}

// P3 (race window): Undo with agentToo is two steps (UndoIf restores the
// withdrawn hand-off to pending and the status to answered, then
// closedByAgent closes and withdraws again). A deliverer pass in between
// sends the hand-off to an agent that has closed the item.
func TestRound4UndoAgentTooWindowSendsHandOff(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	hits := 0
	for i := 0; i < 50 && hits == 0; i++ {
		id := "dk-r4w" + strings.Repeat("0", 5-len(itoa(i))) + itoa(i)
		round2HandOff(t, e, id, "s", "box") // pending, not yet out
		did, err := e.s.DecideLogged(id, Action{Kind: "done"})
		if err != nil {
			t.Fatal(err)
		}
		r4AgentDone(t, e, "s", id, "did it")
		var wg sync.WaitGroup
		stop := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				e.s.deliverAll(e.ctx)
			}
		}()
		err = e.s.Decide(id, Action{Kind: "undo", Decision: did})
		close(stop)
		wg.Wait()
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range mustDeliveries(t, e, id) {
			if d.Kind == "answer" && d.Status != "dropped" {
				hits++
				r4Dump(t, e, id)
			}
		}
	}
	if hits > 0 {
		t.Errorf("the hand-off went out during Undo's window to an agent that had closed the item (%d)", hits)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for ; i > 0; i /= 10 {
		s = string(rune('0'+i%10)) + s
	}
	return s
}

// P4: the matrix. Close kinds x session kinds, agent closes after, then
// Undo, then Reopen. After Undo: closed (done) by the agent, nothing
// pending to the agent; after Reopen: open, and nothing re-sends the
// hand-off.
func TestRound4UndoReopenMatrix(t *testing.T) {
	type sess struct {
		name, machine string
		patch         store.SessionPatch
	}
	cfg := `person = "Cole"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "desk"
mode = "pull"
ssh = "desk.invalid"
[[machine]]
name = "lap"
mode = "push"
`
	e, calls := round3DeskEnvCfg(t, cfg)
	sessions := []sess{
		{"live", "box", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")}},
		{"ended", "desk", store.SessionPatch{Machine: store.Str("desk"), Cwd: store.Str("/w"), State: store.Str("ended"), HasPlugin: store.Bool(true), Kind: store.Str("interactive")}},
		{"opencode", "desk", store.SessionPatch{Machine: store.Str("desk"), Cwd: store.Str("/w"), State: store.Str("ended"), HasPlugin: store.Bool(true), Kind: store.Str("interactive"), Agent: store.Str("opencode")}},
		{"push", "lap", store.SessionPatch{Machine: store.Str("lap"), Cwd: store.Str("/w"), State: store.Str("idle"), HasPlugin: store.Bool(true)}},
	}
	closes := []string{"done", "dismiss", "noise", "remove", "stashclose"}
	n := 0
	for _, ss := range sessions {
		sid := "s-" + ss.name
		e.s.st.PatchSession(sid, ss.patch)
		for _, c := range closes {
			for _, note := range []string{"", "my note"} {
				n++
				id := "dk-r4mx" + strings.Repeat("0", 4-len(itoa(n))) + itoa(n)
				label := ss.name + "/" + c + "/" + note
				var did int64
				var err error
				switch c {
				case "stashclose":
					e.s.st.UpsertItem(store.Item{ID: id, Kind: "human_task", Title: "T " + id, Project: "w", SessionID: sid, Machine: ss.machine, Source: "cli"})
					did, err = e.s.DecideLogged(id, Action{Kind: "stash"})
				case "noise": // on a pending hand-off (answered)
					round2HandOff(t, e, id, sid, ss.machine)
					did, err = e.s.DecideLogged(id, Action{Kind: "noise"})
				case "remove":
					round2HandOff(t, e, id, sid, ss.machine)
					e.s.deliverAll(e.ctx)
					e.s.Decide(id, Action{Kind: "stash"})
					did, err = e.s.DecideLogged(id, Action{Kind: "unstash"})
				default:
					round2HandOff(t, e, id, sid, ss.machine)
					e.s.deliverAll(e.ctx)
					did, err = e.s.DecideLogged(id, Action{Kind: c})
				}
				if err != nil {
					t.Errorf("%s: close: %v", label, err)
					continue
				}
				e.s.deliverAll(e.ctx)
				r4AgentDone(t, e, sid, id, note)
				before := len(mustDeliveries(t, e, id))
				os.WriteFile(calls, nil, 0o644)
				if err := e.s.Decide(id, Action{Kind: "undo", Decision: did}); err != nil {
					t.Errorf("%s: undo: %v", label, err)
					continue
				}
				e.s.deliverAll(e.ctx)
				it, _, _ := e.s.st.GetItem(id)
				ds := mustDeliveries(t, e, id)
				if it.Status != "done" || len(ds) > before { // fewer is fine: Undo deletes a still-pending notice (push machines)
					t.Errorf("%s: after undo status %s, deliveries %d -> %d", label, it.Status, before, len(ds))
					r4Dump(t, e, id)
				}
				for _, d := range ds {
					if d.Status == "pending" {
						t.Errorf("%s: after undo a %s is pending: %.80q", label, d.Kind, d.Text)
					}
				}
				if b, _ := os.ReadFile(calls); len(b) > 0 {
					t.Errorf("%s: undo sent something:\n%s", label, b)
				}
				how := closedHowOf(e, id)
				if note != "" && !strings.Contains(how, note) {
					t.Errorf("%s: ClosedHow %q lacks the agent's note", label, how)
				}
				if !strings.Contains(strings.ToLower(how), "agent closed it") {
					t.Errorf("%s: ClosedHow %q", label, how)
				}
				// Reopen.
				os.WriteFile(calls, nil, 0o644)
				if err := e.s.Decide(id, Action{Kind: "reopen"}); err != nil {
					t.Errorf("%s: reopen: %v", label, err)
					continue
				}
				e.s.deliverAll(e.ctx)
				it, _, _ = e.s.st.GetItem(id)
				if it.Status != "open" || it.AgentClosedAt != 0 || it.AgentNote != "" || it.StashedAt != 0 {
					t.Errorf("%s: after reopen %+v", label, it.Status)
					r4Dump(t, e, id)
				}
				told := 0
				for _, d := range mustDeliveries(t, e, id) {
					if strings.Contains(d.Text, "reopened") {
						told++
					}
					if d.Kind == "answer" && d.Status == "pending" {
						t.Errorf("%s: hand-off pending again after reopen", label)
					}
				}
				if told != 1 {
					t.Errorf("%s: reopen notes %d", label, told)
					r4Dump(t, e, id)
				}
				if b, _ := os.ReadFile(calls); strings.Contains(string(b), "Handed back") {
					t.Errorf("%s: reopen re-sent the hand-off:\n%s", label, b)
				}
			}
		}
	}
}

func round3DeskEnvCfg(t *testing.T, cfg string) (*env, string) {
	bin := t.TempDir()
	calls := bin + "/calls"
	os.WriteFile(bin+"/ssh", []byte("#!/bin/sh\necho \"ARGS: $@\" >> "+calls+"\necho \"STDIN: $(cat)\" >> "+calls+"\nexit 0\n"), 0o755)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	return newEnv(t, cfg), calls
}

// P5: the agent runs docket done twice after Cole's Done, the second time
// without --why. SetAgentClose overwrites agent_note with "" (8bb09cb's
// SetAgentNote only wrote a non-empty note), so the note is lost: from the
// sheet, and from the item an Undo leaves closed by the agent.
func TestRound4SecondAgentDoneWipesNote(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id := "dk-r4nw0001"
	round2HandOff(t, e, id, "s", "box")
	confirmAnswer(t, e, id)
	did, _ := e.s.DecideLogged(id, Action{Kind: "done"})
	r4AgentDone(t, e, "s", id, "restarted it and checked the logs")
	r4AgentDone(t, e, "s", id, "")
	it, _, _ := e.s.st.GetItem(id)
	t.Logf("after two agent dones: agent_note %q; ClosedHow %q", it.AgentNote, closedHowOf(e, id))
	e.s.Decide(id, Action{Kind: "undo", Decision: did})
	it, _, _ = e.s.st.GetItem(id)
	t.Logf("after undo: res %q; ClosedHow %q", it.Resolution, closedHowOf(e, id))
	if !strings.Contains(closedHowOf(e, id), "restarted it") {
		t.Errorf("the agent's note was lost by a second docket done without --why")
	}
}

// P6: a stop that went out (unconfirmed), Undo ("took that back"), Done
// again (a second stop). The first is retried too: the item is closed again.
func TestRound4StopRetriedAfterReclose(t *testing.T) {
	e, calls := round3DeskEnv(t, "")
	e.s.st.PatchSession("s-d", store.SessionPatch{Machine: store.Str("desk"), Cwd: store.Str("/w"), State: store.Str("idle"), HasPlugin: store.Bool(true), Tmux: store.Str("%1"), Kind: store.Str("interactive")})
	id := "dk-r4sr0001"
	round2HandOff(t, e, id, "s-d", "desk")
	e.s.deliverAll(e.ctx)
	for _, d := range deliveriesOf(t, e, id, "answer", "") {
		e.s.st.ConfirmDelivery(d.Nonce)
	}
	did, _ := e.s.DecideLogged(id, Action{Kind: "done"})
	e.s.deliverAll(e.ctx) // stop 1 out by mailbox, unconfirmed
	e.s.Decide(id, Action{Kind: "undo", Decision: did})
	e.s.deliverAll(e.ctx)
	e.s.Decide(id, Action{Kind: "done", Text: "second time"})
	e.s.deliverAll(e.ctx) // stop 2 out
	e.s.st.DB.Exec(`UPDATE deliveries SET sent_at=sent_at-600 WHERE item_id=? AND kind='done'`, id)
	os.WriteFile(calls, nil, 0o644)
	e.s.deliverAll(e.ctx)
	b, _ := os.ReadFile(calls)
	n := strings.Count(string(b), handedBack)
	r4Dump(t, e, id)
	t.Logf("stops re-sent on retry: %d", n)
	if n > 1 {
		t.Errorf("both stops retried (the first one's close was undone)")
	}
}

// P7: top == closing compares action names. A stash of an already-closed
// item (after its stash time aged past 30 days) is "stash" at the top while
// the closing decision is the older "stash" that closed it: Undo of the
// re-stash takes the agentToo path.
func TestRound4ReStashUndoTakesAgentTooPath(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id := "dk-r4rs0001"
	e.file(t, "s", record.Item{ID: id, Kind: "human_task", Title: "restart the box", Project: "w"})
	e.s.Decide(id, Action{Kind: "stash"}) // closes it
	r4AgentDone(t, e, "s", id, "restarted it")
	e.s.st.DB.Exec(`UPDATE items SET stashed_at=stashed_at-31*86400 WHERE id=?`, id)
	before, _, _ := e.s.st.GetItem(id)
	howBefore := closedHowOf(e, id)
	did, err := e.s.DecideLogged(id, Action{Kind: "stash"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.Decide(id, Action{Kind: "undo", Decision: did}); err != nil {
		t.Fatal(err)
	}
	after, _, _ := e.s.st.GetItem(id)
	t.Logf("before: res %q how %q; after undo of the re-stash: res %q how %q", before.Resolution, howBefore, after.Resolution, closedHowOf(e, id))
	if after.Resolution != before.Resolution {
		t.Errorf("undo of a re-stash rewrote the resolution %q -> %q", before.Resolution, after.Resolution)
	}
}

// Render: banners for the states 93eb377 makes.
func TestRound4RenderSheets(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	show := func(label, id string) { t.Logf("%-58s %s", label+":", bannerOf(t, e, id)) }
	// Hand-off delivered, Cole Done, agent closes with note, Cole Undo.
	round2HandOff(t, e, "dk-r4sh0001", "s", "box")
	confirmAnswer(t, e, "dk-r4sh0001")
	did, _ := e.s.DecideLogged("dk-r4sh0001", Action{Kind: "done", Text: "did it at lunch"})
	r4AgentDone(t, e, "s", "dk-r4sh0001", "I had restarted it too")
	show("hand-off, Cole done + agent note", "dk-r4sh0001")
	e.s.Decide("dk-r4sh0001", Action{Kind: "undo", Decision: did})
	show("  then Undo (closed by the agent)", "dk-r4sh0001")
	e.s.Decide("dk-r4sh0001", Action{Kind: "reopen"})
	show("  then Reopen", "dk-r4sh0001")
	// Hand-off delivered, Cole Dismiss, agent closes without note, Undo.
	round2HandOff(t, e, "dk-r4sh0002", "s", "box")
	confirmAnswer(t, e, "dk-r4sh0002")
	did, _ = e.s.DecideLogged("dk-r4sh0002", Action{Kind: "dismiss"})
	r4AgentDone(t, e, "s", "dk-r4sh0002", "")
	show("hand-off, Cole dismiss + agent close (no note)", "dk-r4sh0002")
	e.s.Decide("dk-r4sh0002", Action{Kind: "undo", Decision: did})
	show("  then Undo", "dk-r4sh0002")
	// Open task, Cole Done, agent closes with note, Undo.
	e.file(t, "s", record.Item{ID: "dk-r4sh0003", Kind: "human_task", Title: "rotate the key", Project: "w"})
	did, _ = e.s.DecideLogged("dk-r4sh0003", Action{Kind: "done"})
	r4AgentDone(t, e, "s", "dk-r4sh0003", "rotated it")
	e.s.Decide("dk-r4sh0003", Action{Kind: "undo", Decision: did})
	show("open task, Cole done, agent closed, Undo", "dk-r4sh0003")
	// Open task stashed (closes), agent closes, Undo of the stash.
	e.file(t, "s", record.Item{ID: "dk-r4sh0004", Kind: "human_task", Title: "renew cert", Project: "w"})
	did, _ = e.s.DecideLogged("dk-r4sh0004", Action{Kind: "stash"})
	r4AgentDone(t, e, "s", "dk-r4sh0004", "renewed")
	e.s.Decide("dk-r4sh0004", Action{Kind: "undo", Decision: did})
	show("stash-closed task, agent closed, Undo", "dk-r4sh0004")
	// Removed hand-off, agent closes, Undo of the Remove: back on the Stash, closed.
	round2HandOff(t, e, "dk-r4sh0005", "s", "box")
	confirmAnswer(t, e, "dk-r4sh0005")
	e.s.Decide("dk-r4sh0005", Action{Kind: "stash"})
	did, _ = e.s.DecideLogged("dk-r4sh0005", Action{Kind: "unstash"})
	r4AgentDone(t, e, "s", "dk-r4sh0005", "had done it")
	e.s.Decide("dk-r4sh0005", Action{Kind: "undo", Decision: did})
	show("removed hand-off, agent closed, Undo of Remove", "dk-r4sh0005")
	r4Dump(t, e, "dk-r4sh0005")
}

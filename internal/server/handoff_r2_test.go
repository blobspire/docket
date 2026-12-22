package server

// Review round 2 of PR #42 (the hand-off close): each test failed before its fix.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

func round2HandOff(t *testing.T, e *env, id, sid, machine string) {
	t.Helper()
	e.s.st.UpsertItem(store.Item{ID: id, Kind: "human_task", Title: "Restart " + id, Project: "w", SessionID: sid, Machine: machine, Source: "cli"})
	if err := e.s.Decide(id, Action{Kind: "handoff"}); err != nil {
		t.Fatal(err)
	}
}

// F1: a hand-off the deliverer had in hand when Cole pressed Remove (which
// closes it as Done) goes out; the stop markSent queues says "dismissed ...
// they don't want it done", not "they've done it themselves". Same after a
// Done followed by a stash of the closed item, and a Done's note is lost.
func TestRound2MarkSentStopTextAfterRemove(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")

	// Remove from the Stash.
	round2HandOff(t, e, "dk-r2ms0001", "s", "box")
	if err := e.s.Decide("dk-r2ms0001", Action{Kind: "stash"}); err != nil {
		t.Fatal(err)
	}
	inHand := deliveriesOf(t, e, "dk-r2ms0001", "answer", "pending")[0]
	if err := e.s.Decide("dk-r2ms0001", Action{Kind: "unstash"}); err != nil {
		t.Fatal(err)
	}
	e.s.markSent(inHand, "mailbox")
	stops := deliveriesOf(t, e, "dk-r2ms0001", "done", "")
	if len(stops) != 1 {
		t.Fatalf("Remove: %d stops", len(stops))
	}
	t.Logf("Remove stop: %s", stops[0].Text)
	if !strings.Contains(stops[0].Text, "done it themselves") {
		t.Errorf("Remove closes as Done, but the stop markSent queued says: %s", stops[0].Text)
	}

	// Done with a note, then stashed, before the send finished.
	round2HandOff(t, e, "dk-r2ms0002", "s", "box")
	inHand = deliveriesOf(t, e, "dk-r2ms0002", "answer", "pending")[0]
	e.s.Decide("dk-r2ms0002", Action{Kind: "done", Text: "did it at lunch"})
	e.s.Decide("dk-r2ms0002", Action{Kind: "stash"})
	e.s.markSent(inHand, "mailbox")
	stops = deliveriesOf(t, e, "dk-r2ms0002", "done", "")
	if len(stops) != 1 {
		t.Fatalf("Done+stash: %d stops", len(stops))
	}
	t.Logf("Done+stash stop: %s", stops[0].Text)
	if !strings.Contains(stops[0].Text, "done it themselves") {
		t.Errorf("Done then stash: the stop says: %s", stops[0].Text)
	}
	if !strings.Contains(stops[0].Text, "did it at lunch") {
		t.Errorf("Done's note isn't in the stop markSent queued")
	}
}

// F2: the agent's receipt of the in-hand hand-off is ingested before
// markSent runs (a slow ssh exit): the delivery is 'confirmed', markSent
// sees was='confirmed', no stop is queued, and the status goes back to 'sent'.
func TestRound2ConfirmBeforeMarkSent(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	round2HandOff(t, e, "dk-r2cf0001", "s", "box")
	inHand := deliveriesOf(t, e, "dk-r2cf0001", "answer", "pending")[0]
	e.s.Decide("dk-r2cf0001", Action{Kind: "done"})
	e.s.st.ConfirmDelivery(inHand.Nonce)
	e.s.markSent(inHand, "mailbox")
	if n := len(deliveriesOf(t, e, "dk-r2cf0001", "done", "")); n != 1 {
		t.Errorf("a closed hand-off that reached the agent (confirmed before markSent): %d stops, want 1; deliveries %+v", n, mustDeliveries(t, e, "dk-r2cf0001"))
	}
	if st := e.s.st.DeliveryStatus(inHand.ID); st != "confirmed" {
		t.Errorf("hand-off status after markSent: %s, want confirmed", st)
	}
}

func round2DeskEnv(t *testing.T) (*env, string) {
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\necho \"ARGS: $@\" >> "+calls+"\necho \"STDIN: $(cat)\" >> "+calls+"\nexit 0\n"), 0o755)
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
	return e, calls
}

// F3: a hand-off that went out but wasn't confirmed is retried after
// unconfirmedAfter even once the item is closed: the agent gets the
// hand-off again after the stop (typed into tmux).
func TestRound2RetryResendsAClosedHandOff(t *testing.T) {
	e, calls := round2DeskEnv(t)
	e.s.st.PatchSession("s-d", store.SessionPatch{Machine: store.Str("desk"), Cwd: store.Str("/w"), State: store.Str("idle"), HasPlugin: store.Bool(true), Tmux: store.Str("%1"), Kind: store.Str("interactive")})
	round2HandOff(t, e, "dk-r2rt0001", "s-d", "desk")
	e.s.deliverAll(e.ctx) // hand-off out by mailbox, no receipt yet
	if n := len(deliveriesOf(t, e, "dk-r2rt0001", "answer", "sent")); n != 1 {
		t.Fatalf("hand-off not sent: %+v", mustDeliveries(t, e, "dk-r2rt0001"))
	}
	if err := e.s.Decide("dk-r2rt0001", Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	e.s.deliverAll(e.ctx) // the stop
	os.WriteFile(calls, nil, 0o644)
	e.s.st.DB.Exec(`UPDATE deliveries SET sent_at=sent_at-600 WHERE item_id='dk-r2rt0001' AND kind='answer'`)
	e.s.deliverAll(e.ctx)
	b, _ := os.ReadFile(calls)
	t.Logf("calls after close:\n%s", b)
	if strings.Contains(string(b), "Handed back to you") {
		t.Errorf("the deliverer re-sent the hand-off of a closed item (after its stop)")
	}
}

// F4: same, but the session ended between the hand-off going out and the
// close: no stop (by design), and then the retry resumes the ended session
// with the hand-off of an item Cole already did.
func TestRound2RetryResumesEndedSessionWithClosedHandOff(t *testing.T) {
	e, calls := round2DeskEnv(t)
	e.s.st.PatchSession("s-d", store.SessionPatch{Machine: store.Str("desk"), Cwd: store.Str("/w"), State: store.Str("idle"), HasPlugin: store.Bool(true), Kind: store.Str("interactive")})
	round2HandOff(t, e, "dk-r2rt0002", "s-d", "desk")
	e.s.deliverAll(e.ctx)
	e.s.st.PatchSession("s-d", store.SessionPatch{State: store.Str("ended")})
	if err := e.s.Decide("dk-r2rt0002", Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(calls, nil, 0o644)
	e.s.st.DB.Exec(`UPDATE deliveries SET sent_at=sent_at-600 WHERE item_id='dk-r2rt0002' AND kind='answer'`)
	e.s.deliverAll(e.ctx)
	b, _ := os.ReadFile(calls)
	t.Logf("calls after close:\n%s", b)
	if strings.Contains(string(b), "resume") && strings.Contains(string(b), "Handed back to you") {
		t.Errorf("the deliverer resumed the ended session with the hand-off of a closed item")
	}
}

// F5: the stop is queued while the session is live; the session ends before
// it goes out (it's held 6s for Undo in production, or the machine is down):
// the deliverer resumes the ended session just to say "stop".
func TestRound2StopResumesSessionThatEndedAfterClose(t *testing.T) {
	e, calls := round2DeskEnv(t)
	e.s.st.PatchSession("s-d", store.SessionPatch{Machine: store.Str("desk"), Cwd: store.Str("/w"), State: store.Str("idle"), HasPlugin: store.Bool(true), Kind: store.Str("interactive")})
	round2HandOff(t, e, "dk-r2st0001", "s-d", "desk")
	confirmAnswer(t, e, "dk-r2st0001")
	if err := e.s.Decide("dk-r2st0001", Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	e.s.st.PatchSession("s-d", store.SessionPatch{State: store.Str("ended")})
	os.WriteFile(calls, nil, 0o644)
	e.s.deliverAll(e.ctx)
	b, _ := os.ReadFile(calls)
	t.Logf("calls:\n%s", b)
	if strings.Contains(string(b), "'resume'") {
		t.Errorf("a stop resumed a session that had ended")
	}
}

// Undo after the agent closed. Cole presses Done on a delivered hand-off;
// the agent, which had already finished, closes it with a note (kept beside
// Cole's close). Cole undoes his Done: it stays closed, by the agent.
func TestRound2UndoAfterAgentClosed(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id := "dk-r2ua0001"
	round2HandOff(t, e, id, "s", "box")
	confirmAnswer(t, e, id)
	e.s.Decide(id, Action{Kind: "done"})
	for _, d := range deliveriesOf(t, e, id, "done", "pending") {
		e.s.st.DeliverySent(d.ID, "mailbox")
	}
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: id, Note: "restarted it and checked the logs"}}, ingest.Options{})
	if it, _, _ := e.s.st.GetItem(id); it.AgentNote == "" {
		t.Fatalf("agent note not kept: %+v", it)
	}
	// The undo takes back Cole's close, and leaves the agent's: closed by
	// the agent, with its note, and nothing sent.
	err := e.s.Decide(id, Action{Kind: "undo"})
	it, _, _ := e.s.st.GetItem(id)
	if err != nil || it.Status != "done" || it.Resolution != "restarted it and checked the logs" || len(deliveriesOf(t, e, id, "note", "")) != 0 || len(deliveriesOf(t, e, id, "answer", "pending")) != 0 {
		t.Errorf("undo of Cole's Done after the agent closed it: err %v, status %s, resolution %q", err, it.Status, it.Resolution)
	}
	if got := closedHowOf(e, id); got != "You handed it back; the agent closed it: restarted it and checked the logs" {
		t.Errorf("ClosedHow = %q", got)
	}
	// Undoing a stash of it since is still fine.
	e.s.Decide(id, Action{Kind: "stash"})
	if err := e.s.Decide(id, Action{Kind: "undo"}); err != nil {
		t.Errorf("undo of a stash after the agent's close: %v", err)
	}
}

// Probe: noise on an answered hand-off (a follow-up still on its way after
// the hand-off reached the agent), then undo; and repeated close/undo.
func TestRound2NoiseAfterFollowUpAndRepeat(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id := "dk-r2nz0001"
	round2HandOff(t, e, id, "s", "box")
	confirmAnswer(t, e, id)
	if err := e.s.Decide(id, Action{Kind: "answer", Text: "also the switch"}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Decide(id, Action{Kind: "noise"}); err != nil {
		t.Fatal(err)
	}
	if n := len(deliveriesOf(t, e, id, "done", "pending")); n != 1 {
		t.Errorf("noise after follow-up: %d stops", n)
	}
	if n := len(deliveriesOf(t, e, id, "answer", "pending")); n != 0 {
		t.Errorf("noise left the follow-up on its way")
	}
	e.s.Decide(id, Action{Kind: "undo"})
	if n := len(deliveriesOf(t, e, id, "done", "")); n != 0 {
		t.Errorf("undo noise: %d stops left", n)
	}
	if n := len(deliveriesOf(t, e, id, "answer", "pending")); n != 1 {
		t.Errorf("undo noise: follow-up not back (%d)", n)
	}
	for i := 0; i < 3; i++ {
		for _, k := range []string{"done", "dismiss", "noise"} {
			if err := e.s.Decide(id, Action{Kind: k}); err != nil {
				t.Fatalf("%s: %v", k, err)
			}
			if err := e.s.Decide(id, Action{Kind: "undo"}); err != nil {
				t.Fatalf("undo %s: %v", k, err)
			}
		}
	}
	if n := len(deliveriesOf(t, e, id, "done", "")); n != 0 {
		t.Errorf("repeated close/undo left %d stops", n)
	}
	if n := len(deliveriesOf(t, e, id, "answer", "pending")); n != 1 {
		t.Errorf("repeated close/undo: %d answers pending", n)
	}
	if it, _, _ := e.s.st.GetItem(id); it.Status != "answered" {
		t.Errorf("status %s", it.Status)
	}
}

// Probe: the agent's note answering a Done is kept after Done, stash,
// Remove (both skipped by ClosingDecision).
func TestRound2AgentNoteAfterDoneStashRemove(t *testing.T) {
	e := newEnv(t, "")
	liveSession(e, "s")
	id := "dk-r2an0001"
	round2HandOff(t, e, id, "s", "box")
	confirmAnswer(t, e, id)
	e.s.Decide(id, Action{Kind: "done", Text: "did it"})
	if err := e.s.Decide(id, Action{Kind: "stash"}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Decide(id, Action{Kind: "unstash"}); err != nil {
		t.Fatal(err)
	}
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: id, Note: "I had already changed the config"}}, ingest.Options{})
	if it, _, _ := e.s.st.GetItem(id); it.AgentNote != "I had already changed the config" {
		t.Errorf("Done, stash, Remove: agent note %q", it.AgentNote)
	}
	if n := len(deliveriesOf(t, e, id, "done", "")); n != 1 {
		t.Errorf("Done, stash, Remove: %d stops (want the one from Done)", n)
	}
}

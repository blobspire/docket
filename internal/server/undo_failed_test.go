package server

import (
	"testing"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// docket's own build reported in, then failed (its session known). Stash,
// Undo, Try again: the called-off session must not be told to carry on;
// a new build starts.
func TestTryAgainAfterUndoingAPutAwayOfDocketsFailedBuild(t *testing.T) {
	for _, put := range []string{"stash", "done"} {
		t.Run(put, func(t *testing.T) {
			e, live, _, idea, item, ev := emailBuild(t, "box")
			ev("SessionStart", record.Record{})
			e.s.st.EditIdea(idea, func(x *store.Idea) error {
				x.Status, x.Error = store.IdeaFailed, "the session ended before it finished building"
				return nil
			})
			first := mustIdea(t, e, idea)
			if first.SessionID != "sid-emailbuild" {
				t.Fatalf("setup %+v", first.SessionID)
			}
			for _, k := range []string{put, "undo"} {
				if err := e.s.Decide(item, Action{Kind: k}); err != nil {
					t.Fatal(k, err)
				}
			}
			before := mustIdea(t, e, idea)
			err := e.s.doIdeaAct(e.ctx, before, "retry")
			settle(e)
			now := mustIdea(t, e, idea)
			t.Logf("after undo: %s session %q; retry %v; now %s session %q run %s live %v", before.Status, before.SessionID, err, now.Status, now.SessionID, now.SessionName, liveSessions(live))
			if now.SessionID == "sid-emailbuild" || now.SessionName == first.SessionName {
				t.Errorf("Try again went to the called-off build: %s %q %s", now.Status, now.SessionID, now.SessionName)
			}
			if len(liveSessions(live)) != 1 {
				t.Errorf("Try again didn't start a new build: live %v", liveSessions(live))
			}
		})
	}
}

// An agent's failed work closed (done), Undo, Try again: carries on with the agent.
func TestTryAgainAfterUndoingACloseOfAnAgentsFailedWork(t *testing.T) {
	for _, put := range []string{"done", "dismiss", "noise"} {
		t.Run(put, func(t *testing.T) {
			e, live, _, idea, item, ev := emailBuild(t, "box")
			ev("SessionStart", record.Record{})
			e.s.st.EditIdea(idea, func(x *store.Idea) error {
				x.Status, x.Error = store.IdeaFailed, "ended"
				return nil
			})
			e.s.stopRun(e.ctx, "box", mustIdea(t, e, idea).SessionName, idea)
			const sid = "sid-ordinary12"
			e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: "/w"})
			take := ideaCmd("take", idea)
			take.Event, take.SessionID = "cli.idea", sid
			e.sendFrom(t, "box", take)
			e.s.st.EditIdea(idea, func(x *store.Idea) error {
				x.Status, x.Error = store.IdeaFailed, "ended"
				return nil
			})
			for _, k := range []string{put, "undo"} {
				if err := e.s.Decide(item, Action{Kind: k}); err != nil {
					t.Fatal(k, err)
				}
			}
			before := mustIdea(t, e, idea)
			err := e.s.doIdeaAct(e.ctx, before, "retry")
			settle(e)
			now := mustIdea(t, e, idea)
			t.Logf("after undo %s %q; retry %v; now %s %q live %v", before.Status, before.SessionID, err, now.Status, now.SessionID, liveSessions(live))
			if now.SessionID != sid || len(liveSessions(live)) != 0 {
				t.Errorf("not the agent carrying on")
			}
		})
	}
}

// Two put-aways of an agent's failed work, undone in turn (stash then
// done while stashed): the agent's session comes back after both.
func TestUndoingTwoPutAwaysOfAnAgentsFailedWork(t *testing.T) {
	e, live, _, idea, item, ev := emailBuild(t, "box")
	ev("SessionStart", record.Record{})
	e.s.st.EditIdea(idea, func(x *store.Idea) error { x.Status, x.Error = store.IdeaFailed, "ended"; return nil })
	e.s.stopRun(e.ctx, "box", mustIdea(t, e, idea).SessionName, idea)
	const sid = "sid-ordinary12"
	e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: "/w"})
	take := ideaCmd("take", idea)
	take.Event, take.SessionID = "cli.idea", sid
	e.sendFrom(t, "box", take)
	e.s.st.EditIdea(idea, func(x *store.Idea) error { x.Status, x.Error = store.IdeaFailed, "ended"; return nil })
	for _, k := range []string{"stash", "done", "undo", "undo"} {
		if err := e.s.Decide(item, Action{Kind: k}); err != nil {
			t.Fatal(k, err)
		}
		i := mustIdea(t, e, idea)
		t.Logf("%s: item %s; idea %s %q", k, mustItem(t, e, item).Status, i.Status, i.SessionID)
	}
	before := mustIdea(t, e, idea)
	err := e.s.doIdeaAct(e.ctx, before, "retry")
	settle(e)
	now := mustIdea(t, e, idea)
	t.Logf("retry %v; now %s %q live %v", err, now.Status, now.SessionID, liveSessions(live))
	if now.SessionID != sid || len(liveSessions(live)) != 0 {
		t.Errorf("not the agent carrying on after two undos")
	}
}

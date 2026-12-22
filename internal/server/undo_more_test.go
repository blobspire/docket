package server

import (
	"testing"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

func settle(e *env) {
	for range 2 {
		e.s.startEmailBuilds()
		e.s.placeIdeas(e.ctx)
	}
}

// docket's build fails; an agent of yours takes the idea up; its session
// ends and the idea fails; Try again on the Ideas page resumes that agent
// (Building, its session, but the old docket run's name). Stash, Undo: no
// docket build should start beside the agent you told to carry on.
func TestUndoingAPutAwayAfterAnAgentWasToldToCarryOn(t *testing.T) {
	e, live, _, idea, item, ev := emailBuild(t, "box")
	ev("SessionStart", record.Record{})
	e.s.st.EditIdea(idea, func(x *store.Idea) error {
		x.Status, x.Error = store.IdeaFailed, "the session ended before it finished building"
		return nil
	})
	e.s.stopRun(e.ctx, "box", mustIdea(t, e, idea).SessionName, idea) // the build's tmux is gone
	const sid = "sid-ordinary"
	e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: "/w"})
	take := ideaCmd("take", idea)
	take.Event, take.SessionID = "cli.idea", sid
	e.sendFrom(t, "box", take)
	if i := mustIdea(t, e, idea); i.SessionID != sid {
		t.Fatalf("setup: take: %+v", i)
	}
	// watchIdeas: the agent's session ended over 2 minutes ago.
	e.s.st.EditIdea(idea, func(x *store.Idea) error {
		x.Status, x.Error = store.IdeaFailed, "the session ended before it proposed anything"
		return nil
	})
	if err := e.s.doIdeaAct(e.ctx, mustIdea(t, e, idea), "retry"); err != nil {
		t.Fatal(err)
	}
	i := mustIdea(t, e, idea)
	t.Logf("after Try again: %s session %s run %s, live %v", i.Status, i.SessionID, i.SessionName, liveSessions(live))
	for _, k := range []string{"stash", "undo"} {
		if err := e.s.Decide(item, Action{Kind: k}); err != nil {
			t.Fatal(k, err)
		}
	}
	settle(e)
	now := mustIdea(t, e, idea)
	if len(liveSessions(live)) != 0 {
		t.Fatalf("a docket build started beside the agent you'd told to carry on: idea %s session %q, live %v", now.Status, now.SessionID, liveSessions(live))
	}
}

// After a stash, an agent of yours (that never took the idea) saves it for
// later with docket idea save; then Undo of the stash.
func TestUndoingAPutAwayAfterAnAgentSavedIt(t *testing.T) {
	e, live, _, idea, item, ev := emailBuild(t, "box")
	ev("SessionStart", record.Record{})
	if err := e.s.Decide(item, Action{Kind: "stash"}); err != nil {
		t.Fatal(err)
	}
	const sid = "sid-ordinary"
	e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: "/w"})
	r := ideaCmd("save", idea)
	r.Event, r.SessionID = "cli.idea", sid
	e.sendFrom(t, "box", r)
	it, _, _ := e.s.st.GetItem(item)
	t.Logf("after the agent's save: item %s stashed %d, idea %+v", it.Status, it.StashedAt, mustIdea(t, e, idea).Status)
	err := e.s.Decide(item, Action{Kind: "undo"})
	settle(e)
	it, _, _ = e.s.st.GetItem(item)
	now := mustIdea(t, e, idea)
	t.Logf("undo: %v; item %s stashed %d; idea %s; live %v", err, it.Status, it.StashedAt, now.Status, liveSessions(live))
	if len(liveSessions(live)) != 0 || now.Status != store.IdeaSaved {
		t.Fatalf("after an agent saved it for later, Undo left it %s, live %v", now.Status, liveSessions(live))
	}
}

// A stale Ideas page (it showed the build) saves it for later after the
// stash; then Undo of the stash.
func TestUndoingAPutAwayAfterAStaleIdeasPageSave(t *testing.T) {
	e, live, _, idea, item, ev := emailBuild(t, "box")
	ev("SessionStart", record.Record{})
	stale := mustIdea(t, e, idea)
	if err := e.s.Decide(item, Action{Kind: "stash"}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.doIdeaAct(e.ctx, stale, "save"); err != nil {
		t.Logf("ideas page save: %v", err)
	}
	if err := e.s.Decide(item, Action{Kind: "undo"}); err != nil {
		t.Fatal(err)
	}
	settle(e)
	if now := mustIdea(t, e, idea); len(liveSessions(live)) != 0 {
		t.Fatalf("saved on the Ideas page after the stash, yet Undo of the stash built it: idea %s live %v", now.Status, liveSessions(live))
	}
}

// Reopen of a closed unanswered proposal, then Build it.
func TestReopeningAnUnansweredProposalThenBuildIt(t *testing.T) {
	for _, put := range []string{"stash", "done", "dismiss"} {
		t.Run(put, func(t *testing.T) {
			e, live, idea, item := emailOpen(t)
			for _, a := range []Action{{Kind: put}, {Kind: "reopen"}, {Kind: "choose", Option: 0}} {
				if err := e.s.Decide(item, a); err != nil {
					t.Fatal(a.Kind, err)
				}
			}
			settle(e)
			if now := mustIdea(t, e, idea); now.Status != store.IdeaStarting || len(liveSessions(live)) != 1 {
				t.Fatalf("reopen then Build it: idea %s live %v", now.Status, liveSessions(live))
			}
		})
	}
}

// Laptop and lab builds: stash then Undo brings one new build.
func TestUndoingAStashOnALaptopOrALab(t *testing.T) {
	for _, m := range []string{"mac", "lab"} {
		t.Run(m, func(t *testing.T) {
			e, _, _, idea, item, _ := emailBuild(t, m)
			first := mustIdea(t, e, idea).SessionName
			for _, k := range []string{"stash", "undo"} {
				if err := e.s.Decide(item, Action{Kind: k}); err != nil {
					t.Fatal(k, err)
				}
			}
			settle(e)
			now := mustIdea(t, e, idea)
			if now.Status != store.IdeaStarting || now.SessionName == first || now.SessionName == "" {
				t.Fatalf("idea %s run %q (first %q)", now.Status, now.SessionName, first)
			}
		})
	}
}

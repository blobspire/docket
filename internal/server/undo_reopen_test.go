package server

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// An approved, running build; stash (or close) calls it off; then
// Reopen, which takes back your approval: no new build.
func TestReopeningAPutAwayDoesntBuild(t *testing.T) {
	for _, put := range []string{"stash", "done", "dismiss"} {
		t.Run(put, func(t *testing.T) {
			e, live, _, idea, item, ev := emailBuild(t, "box")
			ev("SessionStart", record.Record{})
			if err := e.s.Decide(item, Action{Kind: put}); err != nil {
				t.Fatal(err)
			}
			settle(e)
			if l := liveSessions(live); len(l) != 0 {
				t.Fatalf("setup: put-away left %v", l)
			}
			err := e.s.Decide(item, Action{Kind: "reopen"})
			settle(e)
			it, _, _ := e.s.st.GetItem(item)
			now := mustIdea(t, e, idea)
			t.Logf("reopen: %v; item %s stashed %d %q; idea %s; live %v", err, it.Status, it.StashedAt, it.Answer, now.Status, liveSessions(live))
			if len(liveSessions(live)) != 0 {
				t.Errorf("Reopen after %s started a new build (docs: reopen takes back approval)", put)
			}
		})
	}
}

// An unanswered proposal is closed; an agent of yours takes the idea
// up (docket idea take); Undo of the close: it stays the agent's.
func TestUndoingAPutAwayOfAnUnansweredProposalAfterAnAgentTookIt(t *testing.T) {
	for _, put := range []string{"done", "dismiss", "stash"} {
		t.Run(put, func(t *testing.T) {
			e, live, idea, item := emailOpen(t)
			if err := e.s.Decide(item, Action{Kind: put}); err != nil {
				t.Fatal(err)
			}
			const sid = "sid-ordinary11"
			e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: "/w"})
			take := ideaCmd("take", idea)
			take.Event, take.SessionID = "cli.idea", sid
			e.sendFrom(t, "box", take)
			if i := mustIdea(t, e, idea); i.SessionID != sid {
				t.Fatalf("setup: take: %+v", i.Status)
			}
			err := e.s.Decide(item, Action{Kind: "undo"})
			settle(e)
			it, _, _ := e.s.st.GetItem(item)
			now := mustIdea(t, e, idea)
			t.Logf("undo: %v; item %s; idea %s session %q; live %v", err, it.Status, now.Status, now.SessionID, liveSessions(live))
			if now.SessionID != sid {
				t.Errorf("the agent that took the idea lost it on Undo: idea %s session %q", now.Status, now.SessionID)
			}
		})
	}
}

// The same, but the Ideas page saved it after the close.
func TestUndoingAPutAwayOfAnUnansweredProposalAfterTheIdeasPage(t *testing.T) {
	e, _, idea, item := emailOpen(t)
	if err := e.s.Decide(item, Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.doIdeaAct(e.ctx, mustIdea(t, e, idea), "save"); err != nil {
		t.Fatal(err)
	}
	err := e.s.Decide(item, Action{Kind: "undo"})
	it, _, _ := e.s.st.GetItem(item)
	now := mustIdea(t, e, idea)
	t.Logf("undo: %v; item %s; idea %s", err, it.Status, now.Status)
	if now.Status != store.IdeaSaved {
		t.Errorf("saved on the Ideas page after the close; Undo of the close made it %s", now.Status)
	}
}

// an approved build fails; an agent of yours takes the idea up and its
// session ends (failed, the agent's session). Before any stash, Try again
// would tell that agent to carry on. Stash, Undo (failed comes back as it
// was), Try again: it tells the agent to carry on, as before.
func TestTryAgainAfterUndoingAPutAwayOfAnAgentsFailedWork(t *testing.T) {
	for _, stash := range []bool{false, true} {
		name := "no-stash"
		if stash {
			name = "stash-undo"
		}
		t.Run(name, func(t *testing.T) {
			e, live, _, idea, item, ev := emailBuild(t, "box")
			ev("SessionStart", record.Record{})
			e.s.st.EditIdea(idea, func(x *store.Idea) error {
				x.Status, x.Error = store.IdeaFailed, "the session ended before it finished building"
				return nil
			})
			e.s.stopRun(e.ctx, "box", mustIdea(t, e, idea).SessionName, idea)
			const sid = "sid-ordinary11"
			e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: "/w"})
			take := ideaCmd("take", idea)
			take.Event, take.SessionID = "cli.idea", sid
			e.sendFrom(t, "box", take)
			e.s.st.EditIdea(idea, func(x *store.Idea) error {
				x.Status, x.Error = store.IdeaFailed, "the session ended before it proposed anything"
				return nil
			})
			if stash {
				for _, k := range []string{"stash", "undo"} {
					if err := e.s.Decide(item, Action{Kind: k}); err != nil {
						t.Fatal(k, err)
					}
				}
			}
			before := mustIdea(t, e, idea)
			err := e.s.doIdeaAct(e.ctx, before, "retry")
			settle(e)
			now := mustIdea(t, e, idea)
			t.Logf("before retry: %s session %q; retry: %v; now %s session %q run %s; live %v", before.Status, before.SessionID, err, now.Status, now.SessionID, now.SessionName, liveSessions(live))
			if len(liveSessions(live)) != 0 || now.SessionID != sid {
				t.Errorf("Try again after %s: a docket build instead of the agent carrying on: idea %s session %q live %v", name, now.Status, now.SessionID, liveSessions(live))
			}
		})
	}
}

// Hammer Undo/stash, Ideas-page actions and agent idea ops at once: no
// deadlock (single DB connection), and at most one live build.
func TestUndoingPutAwaysAtOnceWithEverythingElse(t *testing.T) {
	e, live, _, idea, item, ev := emailBuild(t, "box")
	ev("SessionStart", record.Record{})
	const sid = "sid-ordinary11"
	e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: "/w"})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				for n := 0; n < 15; n++ {
					switch g {
					case 0:
						e.s.Decide(item, Action{Kind: "stash"})
						e.s.Decide(item, Action{Kind: "undo"})
					case 1:
						e.s.doIdeaAct(context.Background(), mustIdea(t, e, idea), []string{"save", "retry", "dismiss", "trust"}[n%4])
					case 2:
						r := ideaCmd([]string{"take", "save"}[n%2], idea)
						r.Event, r.SessionID = "cli.idea", sid
						e.sendFrom(t, "box", r)
					case 3:
						e.s.startEmailBuilds()
						e.s.placeIdeas(e.ctx)
					}
				}
			}(g)
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(90 * time.Second):
		t.Fatal("deadlock: concurrent undo/ideas page/agent ops didn't finish in 90 s")
	}
	t.Logf("live %v; idea %+v", liveSessions(live), mustIdea(t, e, idea).Status)
	if len(liveSessions(live)) > 1 {
		t.Errorf("two builds live: %v", liveSessions(live))
	}
}

// An agent took it up after the close, then Undo, then Build it: docket
// doesn't start its build while the agent is on it.
func TestUndoingAPutAwayAfterAnAgentTookItThenBuildIt(t *testing.T) {
	e, live, idea, item := emailOpen(t)
	if err := e.s.Decide(item, Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	const sid = "sid-ordinary11"
	e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: "/w"})
	take := ideaCmd("take", idea)
	take.Event, take.SessionID = "cli.idea", sid
	e.sendFrom(t, "box", take)
	for _, a := range []Action{{Kind: "undo"}, {Kind: "choose", Option: 0}} {
		if err := e.s.Decide(item, a); err != nil {
			t.Fatal(a.Kind, err)
		}
	}
	settle(e)
	now := mustIdea(t, e, idea)
	sess, _, _ := e.s.st.GetSession(sid)
	t.Logf("idea %s session %q run %s; agent session state %q; live %v", now.Status, now.SessionID, now.SessionName, sess.State, liveSessions(live))
	if len(liveSessions(live)) != 0 {
		t.Errorf("docket started a build while the agent that took the idea up is still working on it")
	}
}

// Build it chosen, then stashed inside the Undo window
// (docket hasn't queued the build yet: idea proposed, no session); Undo of
// the stash, then the window passes: the build starts.
func TestUndoingAStashInsideTheHoldWindow(t *testing.T) {
	e, live, idea, item := emailOpen(t)
	e.s.hold = time.Hour
	for _, a := range []Action{{Kind: "choose", Option: 0}, {Kind: "stash"}, {Kind: "undo"}} {
		if err := e.s.Decide(item, a); err != nil {
			t.Fatal(a.Kind, err)
		}
	}
	settle(e)
	if l := liveSessions(live); len(l) != 0 {
		t.Fatalf("built inside the window: %v", l)
	}
	e.s.hold = 0
	settle(e)
	now := mustIdea(t, e, idea)
	if now.Status != store.IdeaStarting || len(liveSessions(live)) != 1 {
		t.Fatalf("Build it, stash and Undo inside the window, then the window passed: idea %s, live %v", now.Status, liveSessions(live))
	}
}

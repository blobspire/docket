package server

import (
	"testing"
	"time"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// shippedEmailBuild: an approved build said done; the proposal reopened (Build it may be chosen again).
func shippedEmailBuild(t *testing.T) (e *env, live, idea, item string) {
	e, live, _, idea, item, ev := emailBuild(t, "box")
	ev("SessionStart", record.Record{})
	ev("cli.idea", ideaCmd("done", idea))
	if err := e.s.Decide(item, Action{Kind: "reopen"}); err != nil {
		t.Fatal(err)
	}
	if i := mustIdea(t, e, idea); i.Status != store.IdeaBuilt || mustItem(t, e, item).Status != "open" || len(liveSessions(live)) != 0 {
		t.Fatalf("setup: %s %s %v", i.Status, mustItem(t, e, item).Status, liveSessions(live))
	}
	e.s.st.DB.Exec(`UPDATE ideas SET ended_at=ended_at-60`)
	return
}

// Built work, Build it chosen again, then stashed inside the Undo window
// (before docket queued the new build). Stash takes back the approval:
// nothing is built.
func TestStashingABuildAgainInsideTheWindow(t *testing.T) {
	for _, hold := range []time.Duration{time.Hour, 0} {
		t.Run(hold.String(), func(t *testing.T) {
			e, live, idea, item := shippedEmailBuild(t)
			e.s.hold = hold
			for _, a := range []Action{{Kind: "choose", Option: 0}, {Kind: "stash"}} {
				if err := e.s.Decide(item, a); err != nil {
					t.Fatal(a.Kind, err)
				}
			}
			it := mustItem(t, e, item)
			t.Logf("after stash: item %s stashed %d answer %q; idea %s", it.Status, it.StashedAt, it.Answer, mustIdea(t, e, idea).Status)
			e.s.hold = 0
			settle(e)
			now := mustIdea(t, e, idea)
			if l := liveSessions(live); len(l) != 0 {
				t.Errorf("stashed Build it (taken back) still built: idea %s, live %v", now.Status, l)
			}
		})
	}
}

// For comparison: the same with Save for later or a close instead of stash.
func TestClosingABuildAgainInsideTheWindow(t *testing.T) {
	for _, k := range []string{"done", "dismiss", "noise"} {
		t.Run(k, func(t *testing.T) {
			e, live, idea, item := shippedEmailBuild(t)
			e.s.hold = time.Hour
			for _, a := range []Action{{Kind: "choose", Option: 0}, {Kind: k}} {
				if err := e.s.Decide(item, a); err != nil {
					t.Fatal(a.Kind, err)
				}
			}
			e.s.hold = 0
			settle(e)
			if l := liveSessions(live); len(l) != 0 {
				t.Errorf("closed Build it still built: idea %s, live %v", mustIdea(t, e, idea).Status, l)
			}
		})
	}
}

// Undo of "not worth my time" on a running approved build brings it back
// (as stash, done and dismiss do).
func TestUndoingNotWorthMyTimeBuildsAgain(t *testing.T) {
	e, live, _, idea, item, ev := emailBuild(t, "box")
	ev("SessionStart", record.Record{})
	first := mustIdea(t, e, idea)
	for _, a := range []Action{{Kind: "noise"}, {Kind: "undo"}} {
		if err := e.s.Decide(item, a); err != nil {
			t.Fatal(a.Kind, err)
		}
	}
	settle(e)
	i := mustIdea(t, e, idea)
	if l := liveSessions(live); len(l) != 1 || i.SessionName == first.SessionName {
		t.Errorf("undo of noise: idea %s %s live %v", i.Status, i.SessionName, l)
	}
}

// An unanswered proposal is closed or stashed; an agent takes the idea up;
// then Reopen (not Undo). As for Undo, the agent keeps it.
func TestReopeningAfterAnAgentTookIt(t *testing.T) {
	for _, put := range []string{"done", "dismiss", "stash"} {
		t.Run(put, func(t *testing.T) {
			e, live, idea, item := emailOpen(t)
			if err := e.s.Decide(item, Action{Kind: put}); err != nil {
				t.Fatal(err)
			}
			const sid = "sid-ordinary12"
			e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: "/w"})
			take := ideaCmd("take", idea)
			take.Event, take.SessionID = "cli.idea", sid
			e.sendFrom(t, "box", take)
			if i := mustIdea(t, e, idea); i.SessionID != sid {
				t.Fatalf("setup: take: %+v", i.Status)
			}
			err := e.s.Decide(item, Action{Kind: "reopen"})
			now := mustIdea(t, e, idea)
			t.Logf("reopen: %v; item %s; idea %s session %q", err, mustItem(t, e, item).Status, now.Status, now.SessionID)
			if now.SessionID != sid {
				t.Errorf("Reopen took the idea from the agent that took it: idea %s session %q", now.Status, now.SessionID)
			}
			if err := e.s.Decide(item, Action{Kind: "choose", Option: 0}); err != nil {
				t.Fatal(err)
			}
			settle(e)
			if l := liveSessions(live); len(l) != 0 {
				t.Errorf("Build it after Reopen started docket's build beside the agent: %v (idea %s)", l, mustIdea(t, e, idea).Status)
			}
		})
	}
}

// Same, Ideas page saved it after the close, then Reopen.
func TestReopeningAfterTheIdeasPage(t *testing.T) {
	e, _, idea, item := emailOpen(t)
	if err := e.s.Decide(item, Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.doIdeaAct(e.ctx, mustIdea(t, e, idea), "save"); err != nil {
		t.Fatal(err)
	}
	err := e.s.Decide(item, Action{Kind: "reopen"})
	now := mustIdea(t, e, idea)
	t.Logf("reopen: %v; item %s; idea %s", err, mustItem(t, e, item).Status, now.Status)
	if now.Status != store.IdeaSaved {
		t.Errorf("saved on the Ideas page after the close; Reopen made it %s", now.Status)
	}
}

// Built work, Build it chosen again, then stashed or closed and that's
// undone: the build of it again goes ahead after all.
func TestUndoingAPutAwayOfABuildAgain(t *testing.T) {
	for _, put := range []string{"stash", "done", "dismiss", "noise"} {
		t.Run(put, func(t *testing.T) {
			e, live, idea, item := shippedEmailBuild(t)
			e.s.hold = time.Hour
			for _, a := range []Action{{Kind: "choose", Option: 0}, {Kind: put}, {Kind: "undo"}} {
				if err := e.s.Decide(item, a); err != nil {
					t.Fatal(a.Kind, err)
				}
			}
			e.s.hold = 0
			settle(e)
			if now, l := mustIdea(t, e, idea), liveSessions(live); len(l) != 1 {
				t.Errorf("Build it again, %s, Undo: idea %s, live %v", put, now.Status, l)
			}
		})
	}
}

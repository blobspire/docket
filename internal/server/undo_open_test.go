package server

import (
	"testing"

	"github.com/blobspire/docket/internal/store"
)

// emailOpen: an email proposal not yet answered.
func emailOpen(t *testing.T) (e *env, live, idea, item string) {
	t.Helper()
	live, _ = fakeBins(t)
	e, _, th := workEnv(t, true)
	st := e.s.st
	dir := t.TempDir()
	st.SetDir("box", dir, "woodside")
	idea, _ = st.ThreadIdea(th.ID)
	i, _, _ := st.GetIdea(idea)
	item = i.ItemID
	e.s.hold = 0
	return
}

// An unanswered proposal is closed or stashed, then the close is undone
// (item open again), then Build it is chosen: the build should start.
func TestUndoingAPutAwayOfAnUnansweredProposalThenBuildIt(t *testing.T) {
	for _, put := range []string{"stash", "done", "dismiss", "noise"} {
		t.Run(put, func(t *testing.T) {
			e, live, idea, item := emailOpen(t)
			if i := mustIdea(t, e, idea); i.Status != store.IdeaProposed {
				t.Fatalf("setup: %s", i.Status)
			}
			for _, a := range []Action{{Kind: put}, {Kind: "undo"}} {
				if err := e.s.Decide(item, a); err != nil {
					t.Fatal(a.Kind, err)
				}
			}
			it, _, _ := e.s.st.GetItem(item)
			i := mustIdea(t, e, idea)
			t.Logf("after %s+undo: item %s stashed %d, idea %s", put, it.Status, it.StashedAt, i.Status)
			if err := e.s.Decide(item, Action{Kind: "choose", Option: 0}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				e.s.startEmailBuilds()
				e.s.placeIdeas(e.ctx)
			}
			now := mustIdea(t, e, idea)
			if i.Status != store.IdeaProposed || now.Status != store.IdeaStarting || len(liveSessions(live)) != 1 {
				t.Fatalf("after %s, undo, Build it: idea was %s after undo, now %s, live %v", put, i.Status, now.Status, liveSessions(live))
			}
		})
	}
}

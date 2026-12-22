package server

import (
	"context"
	"testing"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// docket's build waits on Claude's trust question (failed, Trust the folder
// offered). Stash calls it off; Undo brings back "failed" as it was, with
// Trust the folder for the called-off run. Tapping it answers that run's
// question: the called-off build would go on.
func TestUndoingAPutAwayNeverTrustsACalledOffRun(t *testing.T) {
	for _, m := range []string{"mac", "box"} {
		t.Run(m, func(t *testing.T) {
			e, _, _, idea, item, _ := emailBuild(t, m)
			run := mustIdea(t, e, idea).SessionName
			e.s.st.EditIdea(idea, func(x *store.Idea) error {
				x.Status, x.Blocked, x.Error = store.IdeaFailed, blockedTrust, trustError(x.Machine, x.Dir)
				return nil
			})
			var trusted []string
			e.s.trustFn = func(ctx context.Context, mm Machine, name, dir string) error {
				trusted = append(trusted, name)
				return nil
			}
			for _, k := range []string{"stash", "undo"} {
				if err := e.s.Decide(item, Action{Kind: k}); err != nil {
					t.Fatal(k, err)
				}
			}
			i := mustIdea(t, e, idea)
			t.Logf("after stash+undo: %s blocked %q run %s (called off: %v)", i.Status, i.Blocked, i.SessionName, e.s.st.CalledOff(store.Session{Idea: idea, Run: run}))
			err := e.s.doIdeaAct(e.ctx, i, "trust")
			starts, _ := e.s.st.StartsForIdea(idea)
			var wanted []string
			for _, st := range starts {
				if st.Op == "trust" && e.s.trustStillWanted(st) {
					wanted = append(wanted, st.Name)
				}
			}
			now := mustIdea(t, e, idea)
			t.Logf("Trust the folder: %v; idea %s run %s; answered on %v; laptop trust starts still wanted %v", err, now.Status, now.SessionName, trusted, wanted)
			for _, n := range append(trusted, wanted...) {
				if n == run {
					t.Fatalf("the trust question of called-off run %s was answered: it goes on building", run)
				}
			}
		})
	}
}

// Stash; the Ideas page dismisses the idea, then saves it; Undo of the
// Ideas page's dismiss of the item, then Undo of the stash.
func TestUndoingAPutAwayAfterTheIdeasPageChangedItAndBack(t *testing.T) {
	e, live, _, idea, item, ev := emailBuild(t, "box")
	ev("SessionStart", record.Record{})
	if err := e.s.Decide(item, Action{Kind: "stash"}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"dismiss", "save"} {
		if err := e.s.doIdeaAct(e.ctx, mustIdea(t, e, idea), a); err != nil {
			t.Fatal(a, err)
		}
	}
	var errs []error
	for range 2 {
		errs = append(errs, e.s.Decide(item, Action{Kind: "undo"}))
	}
	settle(e)
	it, _, _ := e.s.st.GetItem(item)
	now := mustIdea(t, e, idea)
	t.Logf("undos %v; item %s stashed %d %q; idea %s live %v", errs, it.Status, it.StashedAt, it.Answer, now.Status, liveSessions(live))
	if len(liveSessions(live)) != 0 {
		t.Fatalf("saved for later on the Ideas page after the stash, yet built on Undo")
	}
}

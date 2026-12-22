package server

import (
	"context"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/store"
	"strings"
	"testing"
	"time"
)

// Close (or stash) the approved proposal, an agent of yours takes the idea
// up and then saves it for later (docket idea save), then Undo of the close:
// an idea an agent of yours took up stays as it is.
func TestUndoingAPutAwayAfterAnAgentTookAndSavedIt(t *testing.T) {
	for _, put := range []string{"done", "dismiss", "stash"} {
		t.Run(put, func(t *testing.T) {
			e, live, _, idea, item, ev := emailBuild(t, "box")
			ev("SessionStart", record.Record{})
			if err := e.s.Decide(item, Action{Kind: put}); err != nil {
				t.Fatal(err)
			}
			const sid = "sid-ordinary9"
			e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: "/w"})
			for _, op := range []string{"take", "save"} {
				r := ideaCmd(op, idea)
				r.Event, r.SessionID = "cli.idea", sid
				e.sendFrom(t, "box", r)
			}
			if err := e.s.Decide(item, Action{Kind: "undo"}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				e.s.startEmailBuilds()
				e.s.placeIdeas(e.ctx)
			}
			if now := mustIdea(t, e, idea); len(liveSessions(live)) != 0 || now.SessionID != sid {
				t.Fatalf("the agent of yours that took it up and saved it lost it, and docket built it")
			}
		})
	}
}

// Stash (calls off the build), an agent of yours takes the idea (and maybe
// finishes it), then Undo of the stash: no build beside it, and built work
// isn't built again.
func TestUndoingAPutAwayAfterAnAgentTookIt(t *testing.T) {
	for _, then := range []string{"", "done", "save"} {
		t.Run("take-"+then, func(t *testing.T) {
			e, live, _, idea, item, ev := emailBuild(t, "box")
			ev("SessionStart", record.Record{})
			if err := e.s.Decide(item, Action{Kind: "stash"}); err != nil {
				t.Fatal(err)
			}
			const sid = "sid-ordinary9"
			e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: "/w"})
			take := ideaCmd("take", idea)
			take.Event, take.SessionID = "cli.idea", sid
			e.sendFrom(t, "box", take)
			if then != "" {
				r := ideaCmd(then, idea)
				r.Event, r.SessionID = "cli.idea", sid
				e.sendFrom(t, "box", r)
			}
			if err := e.s.Decide(item, Action{Kind: "undo"}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				e.s.startEmailBuilds()
				e.s.placeIdeas(e.ctx)
			}
			if now := mustIdea(t, e, idea); len(liveSessions(live)) != 0 || now.SessionID != sid {
				t.Fatalf("built beside or after the agent that took it: idea %+v, live %v", now, liveSessions(live))
			}
		})
	}
}

// Undo of something other than the put-away (an unstash, a move) while the
// proposal is still on the Stash starts nothing.
func TestUndoingSomethingElseLeavesAPutAwayAlone(t *testing.T) {
	for _, mid := range []Action{{Kind: "unstash"}, {Kind: "reclassify", Project: "elsewhere"}, {Kind: "reclassify", Urgency: "now"}} {
		t.Run(mid.Kind+mid.Project+mid.Urgency, func(t *testing.T) {
			e, live, _, idea, item, ev := emailBuild(t, "box")
			ev("SessionStart", record.Record{})
			for _, a := range []Action{{Kind: "stash"}, mid, {Kind: "undo"}} {
				if err := e.s.Decide(item, a); err != nil {
					t.Fatal(a.Kind, err)
				}
			}
			for range 2 {
				e.s.startEmailBuilds()
				e.s.placeIdeas(e.ctx)
			}
			it, _, _ := e.s.st.GetItem(item)
			now := mustIdea(t, e, idea)
			if it.StashedAt != 0 && (now.Status != store.IdeaSaved || len(liveSessions(live)) != 0) {
				t.Fatalf("proposal still on the Stash (%s), yet idea %s, live %v", it.Status, now.Status, liveSessions(live))
			}
		})
	}
}

// Undoing each put-away in turn brings the build back at the end.
func TestUndoingTwoPutAwaysBringsTheBuildBack(t *testing.T) {
	for _, seq := range []string{"stash done undo undo", "done stash undo undo", "dismiss stash undo undo", "stash noise undo undo", "stash unstash stash undo undo undo"} {
		t.Run(strings.ReplaceAll(seq, " ", "-"), func(t *testing.T) {
			e, live, _, idea, item, ev := emailBuild(t, "box")
			ev("SessionStart", record.Record{})
			for _, k := range strings.Fields(seq) {
				if err := e.s.Decide(item, Action{Kind: k}); err != nil {
					t.Fatal(k, err)
				}
			}
			for range 2 {
				e.s.startEmailBuilds()
				e.s.placeIdeas(e.ctx)
			}
			it, _, _ := e.s.st.GetItem(item)
			now := mustIdea(t, e, idea)
			if it.Status != "answered" || it.StashedAt != 0 || !approvedBuild(it) {
				t.Fatalf("setup: item %s stashed %d %q", it.Status, it.StashedAt, it.Answer)
			}
			if now.Status != store.IdeaStarting || len(liveSessions(live)) != 1 {
				t.Fatalf("every put-away undone, Build it approved, but idea %s, live %v", now.Status, liveSessions(live))
			}
		})
	}
}

// An Ideas-page action that's refused (a stale page's Try again on a saved
// idea) changes nothing: Undo of the stash still brings the build back.
func TestARefusedIdeasPageActionKeepsAPutAway(t *testing.T) {
	e, live, _, idea, item, ev := emailBuild(t, "box")
	ev("SessionStart", record.Record{})
	if err := e.s.Decide(item, Action{Kind: "stash"}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.doIdeaAct(e.ctx, mustIdea(t, e, idea), "retry"); err == nil {
		t.Fatal("setup: retry of a saved idea went through")
	}
	if err := e.s.Decide(item, Action{Kind: "undo"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		e.s.startEmailBuilds()
		e.s.placeIdeas(e.ctx)
	}
	if now := mustIdea(t, e, idea); now.Status != store.IdeaStarting || len(liveSessions(live)) != 1 {
		t.Fatalf("Undo of the stash after a refused Ideas-page action: idea %s, live %v", now.Status, liveSessions(live))
	}
}

// A slow trust answer (over SSH, up to a minute) meets the help tick 45 s
// on: what the screen shows then is from before the answer, and doesn't
// fail it again.
func TestASlowTrustAnswerMeetsTheTick(t *testing.T) {
	ntfy, _ := fakeNtfy(t)
	e := newEnv(t, trustCfg(ntfy.URL))
	st := e.s.st
	got := e.captureStarts()
	screen := map[string]sessions.Peek{}
	e.s.peekFn = func(ctx context.Context, m Machine, name string) (sessions.Peek, error) { return screen[name], nil }
	st.UpsertItem(store.Item{ID: "dk-zz9tr001", Kind: "issue", Source: "cli", Title: "x", Project: "newproj"})
	mustAsk(t, e, "dk-zz9tr001", "What is this?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-zz9tr001")
	screen[h.Run] = sessions.Peek{State: "trust", Dir: h.Dir}
	startedAgo(e, h, time.Minute)
	e.s.helpTick(e.ctx)
	e.s.trustFn = func(ctx context.Context, m Machine, name, dir string) error {
		// The tick, 46 s into this answer: the question is still on screen.
		startedAgo(e, onlyHelper(t, e, "dk-zz9tr001"), 46*time.Second)
		e.s.helpTick(e.ctx)
		screen[name] = sessions.Peek{State: "running"}
		return nil
	}
	q := qByText(t, e, "dk-zz9tr001", "What is this?")
	err := e.s.Decide("dk-zz9tr001", Action{Kind: "ask-retry", To: q.ID})
	f := onlyHelper(t, e, "dk-zz9tr001")
	q = qByText(t, e, "dk-zz9tr001", "What is this?")
	if err != nil || f.Status != store.HelpStarting || q.Status != store.AskSent || len(*got) != 1 {
		t.Fatalf("after a slow answer: %v; helper %s %q; question %s %q; %d starts", err, f.Status, f.Error, q.Status, q.Error, len(*got))
	}
}

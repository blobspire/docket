package server

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// Random walks over decisions, Ideas-page actions and agent ops on an email
// proposal. Invariants after each step (and settle): at most one docket
// build live; a live build only on an answered, approved, un-stashed item,
// whose idea no agent has.
func TestUndoWalks(t *testing.T) {
	seeds, _ := strconv.Atoi(os.Getenv("DOCKET_UNDO_WALKS"))
	if seeds == 0 {
		seeds = 50 // DOCKET_UNDO_WALKS=300 for more
	}
	steps := 25
	ops := []string{"choose0", "choose0", "choose0", "choose1", "stash", "unstash", "done", "dismiss", "noise", "undo", "undo", "undo", "reopen",
		"page-save", "page-dismiss", "page-retry", "agent-take", "agent-save", "agent-done", "fail", "report-in", "late-old", "pass", "pass", "pass", "pass"}
	var bad []string
	builds, undos := 0, 0
	for seed := 1; seed <= seeds; seed++ {
		e, live, idea, item := emailOpen(t)
		r := rand.New(rand.NewSource(int64(seed)))
		var seq []string
		const agent = "sid-agentwalk"
		e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: agent, Cwd: "/w"})
		oldRun := ""
		e.s.hold = time.Hour
		for n := 0; n < steps; n++ {
			op := ops[r.Intn(len(ops))]
			var err error
			i := mustIdea(t, e, idea)
			beforeLive := strings.Join(liveSessions(live), ",")
			if oldRun == "" && i.SessionName != "" {
				oldRun = i.SessionName
			}
			switch op {
			case "choose0":
				err = e.s.Decide(item, Action{Kind: "choose", Option: 0})
			case "choose1":
				err = e.s.Decide(item, Action{Kind: "choose", Option: 1})
			case "stash", "unstash", "done", "dismiss", "noise", "undo", "reopen":
				err = e.s.Decide(item, Action{Kind: op})
			case "page-save":
				err = e.s.doIdeaAct(e.ctx, i, "save")
			case "page-dismiss":
				err = e.s.doIdeaAct(e.ctx, i, "dismiss")
			case "page-retry":
				err = e.s.doIdeaAct(e.ctx, i, "retry")
			case "agent-take", "agent-save", "agent-done":
				c := ideaCmd(strings.TrimPrefix(op, "agent-"), idea)
				c.Event, c.SessionID = "cli.idea", agent
				e.sendFrom(t, "box", c)
			case "fail":
				if i.Status == store.IdeaStarting || i.Status == store.IdeaBuilding || i.Status == store.IdeaResearching {
					e.s.st.EditIdea(idea, func(x *store.Idea) error { x.Status, x.Error = store.IdeaFailed, "ended"; return nil })
				}
			case "report-in":
				if i.SessionName != "" && (i.Status == store.IdeaStarting) {
					e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: "sid-r" + i.SessionName[len(i.SessionName)-6:], Cwd: "/w",
						Env: map[string]string{"DOCKET_IDEA": idea, "DOCKET_RUN": i.SessionName}})
				}
			case "pass":
				e.s.hold = 0
				settle(e)
				e.s.hold = time.Hour
			case "late-old":
				if oldRun != "" {
					e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: "sid-lateold01", Cwd: "/w",
						Env: map[string]string{"DOCKET_IDEA": idea, "DOCKET_RUN": oldRun}})
				}
			}
			prevLive := strings.Join(liveSessions(live), ",")
			_ = prevLive
			settle(e)
			it := mustItem(t, e, item)
			now := mustIdea(t, e, idea)
			errs := ""
			if err != nil {
				errs = "!"
			}
			seq = append(seq, op+errs)
			l := liveSessions(live)
			started := len(l) > 0 && !strings.Contains(beforeLive, l[len(l)-1])
			desc := fmt.Sprintf("item %s stashed=%v ans=%q; idea %s sess=%q run=%s; live %v", it.Status, it.StashedAt > 0, it.Answer, now.Status, now.SessionID, now.SessionName, l)
			var why string
			if started {
				builds++
			}
			if op == "undo" && err == nil {
				undos++
			}
			switch {
			case len(l) > 1:
				why = "two builds live"
			case !started:
			case started && false:
			case len(l) == 1 && now.SessionID == agent:
				why = "build live beside the agent that has the idea"
			case len(l) == 1 && (it.Status != "answered" || !approvedBuild(it)):
				why = "build live without an approved answer"
			case len(l) == 1 && it.StashedAt > 0:
				why = "build live on a stashed item"
			}
			if why != "" {
				bad = append(bad, fmt.Sprintf("seed %d: %s after %s\n    %s", seed, why, strings.Join(seq, ","), desc))
				break
			}
		}
	}
	t.Logf("%d builds started, %d undos taken", builds, undos)
	for _, b := range bad {
		t.Log(b)
	}
	if len(bad) > 0 {
		t.Errorf("%d walks broke an invariant", len(bad))
	}
}

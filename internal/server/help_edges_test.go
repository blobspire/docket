package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// Where the rules in help_limits_test.go and help_calloff_test.go meet other
// things: ordinary agents, the Ideas page, replies that come late, gaps.

// A stop is only believed if nothing was bringing its session up when the
// stop was sent, and nothing has begun to since, whenever its reply comes.
func TestAStopsReplyCanComeLate(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", t.TempDir(), "site")
	h := siteHelper(t, e, "dk-latestop", "sid-latestop")
	run := func() store.Run { r, _ := st.GetRun(h.Run); return r }
	during := func() {}
	e.s.stopFn = func(Machine, string, string) (bool, error) { during(); return false, nil }
	try := func(what, want string) {
		t.Helper()
		ageAll(e, 61)
		e.s.stopRuns(e.ctx)
		if got := run().State; got != want {
			t.Fatalf("%s: it's %s, want %s", what, got, want)
		}
	}
	st.RaiseRun(h.Run)
	st.StopRun(h.Run, false)
	during = func() { st.RaiseOver(h.Run) }
	try("a resume that was under way ended before the reply came", store.RunStop)
	during = func() {}
	try("nothing under way", store.RunStopped)

	st.RaiseRun(h.Run)
	st.RaiseOver(h.Run)
	st.StopRun(h.Run, true)
	during = func() { // it's wanted again, resumed, and then to be stopped after all
		st.RaiseRun(h.Run)
		st.RaiseOver(h.Run)
		st.StopRun(h.Run, false)
	}
	try("it was resumed meanwhile", store.RunStop)
	during = func() {}
	try("nothing since", store.RunStopped)
}

// A day without anything happening doesn't start over with each gap: a
// laptop that sleeps every night, a failed pull, a restart. But a machine
// isn't asked until docket has been in touch for a while.
func TestADayDoesntStartOver(t *testing.T) {
	for _, state := range []string{"busy", "waiting"} {
		t.Run("laptop-nights-"+state, func(t *testing.T) {
			e := newEnv(t, askCfg)
			st := e.s.st
			h := macHelper(t, e, "dk-nights01", "sid-nights01")
			st.PatchSession("sid-nights01", store.SessionPatch{State: &state})
			awake := 0
			for hour := 0; hour < 72; hour++ {
				if hour%24 < 8 {
					awake = 0
					asleep(e)
				} else {
					wake(e, "mac")
				}
				e.s.helpTick(e.ctx)
				if r, _ := st.GetRun(h.Run); r.State == store.RunStop {
					if hour < 24 || awake < 1 || !r.OnlyIdle {
						t.Fatalf("after %d hours, %d of them since it woke: %+v", hour, awake, r)
					}
					return
				}
				awake++
				ageAll(e, 3600)
				if hour%24 >= 8 {
					wake(e, "mac")
				}
			}
			t.Fatal("three days, and its machine was never asked")
		})
	}
	for name, gap := range map[string]func(e *env){
		"failed-pull": func(e *env) { e.s.st.MachineError("lab", "x"); e.s.noteReach(); e.s.st.MachineSeen("lab") },
		"restart":     func(e *env) { e.s.forgetReach() },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, askCfg)
			st := e.s.st
			e.captureStarts()
			stops := 0
			e.s.stopFn = func(_ Machine, _, ifIdle string) (bool, error) { stops++; return true, nil }
			st.SetDir("lab", "/lab/site", "site")
			st.UpsertItem(store.Item{ID: "dk-gaps0001", Kind: "issue", Source: "cli", Title: "x", Project: "site", Machine: "lab"})
			mustAsk(t, e, "dk-gaps0001", "Q1", "")
			e.s.helpTick(e.ctx)
			e.reportIn(t, onlyHelper(t, e, "dk-gaps0001"), "sid-gaps0001")
			e.says(t, "lab", "sid-gaps0001", "dk-gaps0001", "A1", nil)
			st.PatchSession("sid-gaps0001", store.SessionPatch{State: store.Str("busy")})
			for hour := range 72 {
				if hour%12 == 0 {
					gap(e)
				}
				e.s.helpTick(e.ctx)
				ageAll(e, 3600)
			}
			if stops == 0 {
				t.Fatal("three days, and its machine was never asked")
			}
		})
	}
}

// One that has ended is no different: it's a day from then.
func TestADayStartsWhenItEnds(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	stops := 0
	e.s.stopFn = func(Machine, string, string) (bool, error) { stops++; return false, nil }
	st.SetDir("box", t.TempDir(), "site")
	siteHelper(t, e, "dk-endedat1", "sid-endedat1")
	ageAll(e, 10*3600)
	st.PatchSession("sid-endedat1", store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Unix())})
	ageAll(e, 20*3600) // 30 since anything else
	e.s.helpTick(e.ctx)
	if stops != 0 {
		t.Fatal("stopped 20 hours after it ended")
	}
	ageAll(e, 5*3600)
	e.s.helpTick(e.ctx)
	if stops != 1 {
		t.Fatalf("25 hours after it ended, %d stops", stops)
	}
}

// Time docket's own computer was asleep doesn't count either.
func TestDocketsOwnSleepDoesntCount(t *testing.T) {
	e := newEnv(t, askCfg)
	e.s.noteReach()
	ageAll(e, 7200)
	e.s.noteReach()
	if w := e.s.waited(e.m, 0); w < time.Hour {
		t.Fatalf("it was looking all along: %v", w)
	}
	e.s.reachAt -= 7200 // the last time it looked
	e.s.noteReach()
	if w := e.s.waited(e.m, 0); w > time.Minute {
		t.Fatalf("it hadn't looked for 2 hours, and they count: %v", w)
	}
}

// A try at starting or resuming a session is recorded before it's made, and
// until it's certain how it went.
func TestATryIsRecordedUntilItsCertain(t *testing.T) {
	for what, c := range map[string]struct {
		err  error
		open bool // still recorded
		gone bool // it never started
	}{
		"it worked":       {nil, false, false},
		"it was refused":  {&remoteError{"no", true, false}, false, true},
		"never connected": {&remoteError{"ssh: connect to host lab", false, true}, false, true},
		"can't tell":      {&remoteError{"Connection to lab closed by remote host.", false, false}, true, false},
	} {
		t.Run("start/"+strings.ReplaceAll(what, " ", "-"), func(t *testing.T) {
			e := newEnv(t, askCfg)
			st := e.s.st
			st.SetDir("lab", "/lab/site", "site")
			st.UpsertItem(store.Item{ID: "dk-tryopen1", Kind: "issue", Source: "cli", Title: "x", Project: "site", Machine: "lab"})
			run := ""
			e.s.startFn = func(_ context.Context, m Machine, _ string, _ []string) error {
				if m.Name != "lab" {
					return errors.New("not here")
				}
				run = onlyHelper(t, e, "dk-tryopen1").Run
				if r, _ := st.GetRun(run); r.RaisedAt == 0 {
					t.Error("it isn't recorded before it's tried")
				}
				return c.err
			}
			mustAsk(t, e, "dk-tryopen1", "Q1", "")
			e.s.helpTick(e.ctx)
			r, ok := st.GetRun(run)
			if ok == c.gone || (r.RaisedAt > 0) != c.open {
				t.Fatalf("its run is there: %v, and the try is still recorded: %v", ok, r.RaisedAt > 0)
			}
		})
		t.Run("resume/"+strings.ReplaceAll(what, " ", "-"), func(t *testing.T) {
			e := newEnv(t, askCfg)
			st := e.s.st
			e.captureStarts()
			dir := t.TempDir()
			exit, says := 0, ""
			var r *remoteError
			if errors.As(c.err, &r) {
				if says, exit = r.msg, 255; r.refused {
					exit = 1
				}
				if r.noConn {
					says += " port 22: x"
				}
			}
			os.WriteFile(filepath.Join(dir, "ssh"), []byte(fmt.Sprintf("#!/bin/sh\ncat > /dev/null\necho %q >&2\nexit %d\n", says, exit)), 0o755)
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			st.SetDir("lab", "/lab/site", "site")
			st.UpsertItem(store.Item{ID: "dk-tryopen2", Kind: "issue", Source: "cli", Title: "x", Project: "site", Machine: "lab"})
			mustAsk(t, e, "dk-tryopen2", "Q1", "")
			e.s.helpTick(e.ctx)
			h := onlyHelper(t, e, "dk-tryopen2")
			e.reportIn(t, h, "sid-tryopen2")
			e.says(t, "lab", "sid-tryopen2", "dk-tryopen2", "A1", nil)
			st.PatchSession("sid-tryopen2", store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Add(-time.Hour).Unix()), Cwd: store.Str("/lab/site")})
			mustAsk(t, e, "dk-tryopen2", "Q2", h.ID)
			e.s.followTick(e.ctx)
			e.s.deliverAll(e.ctx)
			got, _ := st.GetRun(h.Run)
			if got.Raises != 2 || (got.RaisedAt > 0) != c.open {
				t.Fatalf("%d tries, and the last is still recorded: %v", got.Raises, got.RaisedAt > 0)
			}
		})
	}
	t.Run("withdrawn", func(t *testing.T) {
		e := newEnv(t, askCfg)
		st := e.s.st
		e.captureStarts()
		dir := t.TempDir()
		st.SetDir("box", dir, "site")
		h := siteHelper(t, e, "dk-tryopen3", "sid-tryopen3")
		st.PatchSession("sid-tryopen3", store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(1), Cwd: store.Str(dir)})
		mustAsk(t, e, "dk-tryopen3", "Q2", h.ID)
		e.s.followTick(e.ctx)
		q := qByText(t, e, "dk-tryopen3", "Q2")
		d, _ := st.GetDelivery(q.DeliveryID)
		st.FailQuestion(q.ID, "x") // just as it's about to be sent
		e.s.deliverOne(e.ctx, d, false)
		if r, _ := st.GetRun(h.Run); r.RaisedAt != 0 {
			t.Fatal("a resume that was never tried is still recorded")
		}
	})
}

// "Already running" means an earlier try worked only if one might have.
func TestAlreadyRunningIsntAlwaysSent(t *testing.T) {
	live, _ := fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	dir := t.TempDir()
	st.SetDir("box", dir, "site")
	h := siteHelper(t, e, "dk-already1", "sid-already1")
	if l := liveSessions(live); len(l) != 1 || l[0] != h.Run {
		t.Fatalf("setup: %v", l)
	}
	// Its session has another id now (/clear), so the one docket knows ended.
	st.PatchSession("sid-already1", store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Add(-time.Hour).Unix()), Cwd: store.Str(dir)})
	mustAsk(t, e, "dk-already1", "Q2", h.ID)
	e.s.followTick(e.ctx)
	for range 4 {
		e.s.deliverAll(e.ctx)
		if d, _ := st.GetDelivery(qByText(t, e, "dk-already1", "Q2").DeliveryID); d.Status == "sent" {
			t.Fatal("nobody got it, and it counts as sent")
		}
	}
	e.s.helpTick(e.ctx)
	if q := qByText(t, e, "dk-already1", "Q2"); q.Status != store.AskFailed || !strings.Contains(q.Error, "already running") {
		t.Fatalf("%s %q", q.Status, q.Error)
	}
}

// Only what docket started is resumed as a helper: not a session that says
// it's one, whatever run it names.
func TestAClaimedHelperIsntResumed(t *testing.T) {
	live, _ := fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	dir := t.TempDir()
	st.SetDir("box", dir, "site")
	h, other := siteHelper(t, e, "dk-claimed1", "sid-claimed1"), siteHelper(t, e, "dk-claimed2", "sid-claimed2")
	before := len(liveSessions(live))
	for n, run := range []string{"", other.Run, h.ID + "-99"} {
		sid, id := fmt.Sprintf("sid-claims%02d", n), fmt.Sprintf("dk-claims%02d", n)
		env := map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": run}
		e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: dir, Env: env})
		e.sendFrom(t, "box", record.Record{Event: "cli.file", SessionID: sid, Cwd: dir, Env: env, Item: &record.Item{ID: id, Kind: "ask", Title: "x", Project: "site", Options: []string{"a"}}})
		st.PatchSession(sid, store.SessionPatch{State: store.Str("ended")})
		if err := e.s.Decide(id, Action{Kind: "choose", Option: 0}); err != nil {
			t.Fatal(err)
		}
		e.s.deliverAll(e.ctx)
		ds, _ := st.ItemDeliveries(id)
		if len(liveSessions(live)) != before || ds[0].Status != "dropped" {
			t.Errorf("run %q: %s, live %v", run, ds[0].Status, liveSessions(live))
		}
	}
}

// ---- calling work off ------------------------------------------------------------

// An ordinary agent that took up a saved plan only loses the idea when the
// human takes that back. Its other work goes on.
func TestCallingOffLeavesOrdinaryAgentsAlone(t *testing.T) {
	for how, undo := range map[string][2]Action{
		"save, undo":     {{Kind: "choose", Option: 1}, {Kind: "undo"}},
		"stash, reopen":  {{Kind: "stash"}, {Kind: "reopen"}},
		"save, dismiss":  {{Kind: "choose", Option: 1}, {Kind: "dismiss"}},
		"an older build": {{Kind: "choose", Option: 1}, {Kind: "undo"}},
	} {
		t.Run(strings.NewReplacer(" ", "-", ",", "").Replace(how), func(t *testing.T) {
			e, _, th := workEnv(t, true)
			st := e.s.st
			e.captureStarts()
			var stops []string
			e.s.stopFn = func(_ Machine, name, _ string) (bool, error) { stops = append(stops, name); return false, nil }
			idea, _ := st.ThreadIdea(th.ID)
			i, _, _ := st.GetIdea(idea)
			e.s.hold = 0
			if err := e.s.Decide(i.ItemID, undo[0]); err != nil {
				t.Fatal(err)
			}
			const sid = "sid-ordinary1"
			if how == "an older build" { // one docket started, before this
				st.EditIdea(idea, func(x *store.Idea) error { x.SessionName = idea + "-1"; return nil })
			}
			e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: "/w"})
			st.PatchSession(sid, store.SessionPatch{HasPlugin: store.Bool(true)})
			take := ideaCmd("take", idea)
			take.Event, take.SessionID = "cli.idea", sid
			e.sendFrom(t, "box", take)
			e.sendFrom(t, "box", record.Record{Event: "cli.file", SessionID: sid, Item: &record.Item{ID: "dk-unrelate", Kind: "ask", Title: "Other work?", Project: "site", Options: []string{"a", "b"}}})
			e.sendFrom(t, "box", record.Record{Event: "cli.file", SessionID: sid, Item: &record.Item{ID: "dk-unrelat2", Kind: "review", Title: "More of it", Project: "site"}})
			if err := e.s.Decide("dk-unrelate", Action{Kind: "choose", Option: 0}); err != nil {
				t.Fatal(err)
			}
			mustAsk(t, e, "dk-unrelat2", "How is it going?", store.ViaOwn)
			if now, _, _ := st.GetIdea(idea); now.SessionID != sid {
				t.Fatalf("setup: %+v", now)
			}
			if err := e.s.Decide(i.ItemID, undo[1]); err != nil {
				t.Fatal(err)
			}
			if now, _, _ := st.GetIdea(idea); now.SessionID != "" {
				t.Errorf("it still has the idea: %+v", now)
			}
			for range 8 {
				ageAll(e, 61)
				e.s.stopRuns(e.ctx)
			}
			ds, _ := st.ItemDeliveries("dk-unrelate")
			sess, _, _ := st.GetSession(sid)
			if q := qByText(t, e, "dk-unrelat2", "How is it going?"); ds[0].Status != "pending" || q.Status != store.AskSent || sess.State == "ended" || len(stops) != 0 {
				t.Fatalf("its other answer is %s (%s), its question %s, its session %s, and docket stopped %v", ds[0].Status, ds[0].Error, q.Status, sess.State, stops)
			}
			if st.CalledOff(store.Session{ID: sid, Idea: idea}) {
				t.Error("it counts as a build that was called off")
			}
		})
	}
}

// What's withdrawn when a build is called off is everything on its way to
// it, under every id it's had, and nothing else's.
func TestCallingOffTakesBackWhatsOnItsWay(t *testing.T) {
	e, _, _, idea, item, ev := emailBuild(t, "box")
	st := e.s.st
	i, _, _ := st.GetIdea(idea)
	ev("SessionStart", record.Record{})
	env := map[string]string{"DOCKET_IDEA": idea, "DOCKET_RUN": i.SessionName}
	e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: "sid-cleared01", Cwd: "/w", Env: env})
	e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: "sid-bystander", Cwd: "/w"})
	for n, sid := range []string{"sid-emailbuild", "sid-cleared01", "sid-bystander"} {
		id := fmt.Sprintf("dk-onitsway%d", n)
		st.UpsertItem(store.Item{ID: id, Kind: "review", Source: "cli", Title: "x", Project: "site", SessionID: sid, Machine: "box"})
		q := store.Talk{ID: "ask-" + sid, ItemID: id, Who: "you", Via: store.ViaOwn, Text: "How?", SessionID: sid, Machine: "box"}
		if err := st.AskOwn(q, store.Delivery{ID: "dl-" + sid, ItemID: id, Machine: "box", SessionID: sid, Nonce: "n" + sid, Text: "t", Kind: "ask"}); err != nil {
			t.Fatal(err)
		}
	}
	// (An answer that's been sent could still be sent again, too.)
	for _, sid := range []string{"sid-cleared01", "sid-bystander"} {
		st.AddDelivery(store.Delivery{ID: "dl-answer-" + sid, ItemID: "dk-onitsway9", Machine: "box", SessionID: sid, Nonce: "a" + sid, Text: "t"})
	}
	st.DB.Exec(`UPDATE deliveries SET status='sent' WHERE id='dl-sid-cleared01' OR id LIKE 'dl-answer-%'`)
	if err := e.s.Decide(item, Action{Kind: "undo"}); err != nil {
		t.Fatal(err)
	}
	for sid, want := range map[string]string{"sid-emailbuild": "failed dropped", "sid-cleared01": "failed dropped", "sid-bystander": "sent pending"} {
		q, _ := st.GetTalk("ask-" + sid)
		d, _ := st.GetDelivery("dl-" + sid)
		if got := q.Status + " " + d.Status; got != want {
			t.Errorf("%s: %s, want %s", sid, got, want)
		}
	}
	for sid, want := range map[string]string{"sid-cleared01": "dropped", "sid-bystander": "sent"} {
		if d, _ := st.GetDelivery("dl-answer-" + sid); d.Status != want {
			t.Errorf("%s: an answer that's been sent is %s, want %s", sid, d.Status, want)
		}
	}
	// It isn't a helper for that: what it does elsewhere is an ordinary
	// agent's.
	closed := 0
	e.file(t, "sid-bystander", record.Item{ID: "dk-bystandr", Kind: "issue", Title: "x", Project: "site"})
	e.send(t, record.Record{Event: "cli.done", SessionID: "sid-emailbuild", Machine: "box", Done: &record.Done{ItemID: "dk-bystandr"}}, ingest.Options{HelperClosed: func(store.Item, string) { closed++ }})
	if closed != 0 {
		t.Error("a build that was called off counts as a helper")
	}
}

// It's one step: when it can't all be recorded, nothing is, and docket tries
// again, unless something has moved the idea on meanwhile.
func TestACallOffThatCantBeRecordedIsTriedAgain(t *testing.T) {
	for how, want := range map[string]string{"undo": store.IdeaProposed, "dismiss": store.IdeaDismissed, "done": store.IdeaDismissed, "stash": store.IdeaSaved} {
		for _, since := range []string{"", "failed", "built", "decided", "another"} {
			t.Run(how+"-"+since, func(t *testing.T) {
				e, live, _, idea, item, ev := emailBuild(t, "box")
				st := e.s.st
				ev("SessionStart", record.Record{})
				st.DB.Exec(`CREATE TRIGGER nope BEFORE INSERT ON helper_runs BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
				if err := e.s.Decide(item, Action{Kind: how}); err != nil {
					t.Fatal(err)
				}
				e.s.retryCallOffs()
				if i, _, _ := st.GetIdea(idea); i.Status != store.IdeaBuilding || i.SessionID != "sid-emailbuild" || len(liveSessions(live)) != 1 {
					t.Fatalf("half of it was done: %+v, live %v", i, liveSessions(live))
				}
				want, off := want, true
				st.EditIdea(idea, func(x *store.Idea) error {
					switch since {
					case "failed": // it only looks that way
						x.Status = store.IdeaFailed
					case "built":
						if x.Status = store.IdeaBuilt; want != store.IdeaProposed {
							want, off = store.IdeaBuilt, false // as if it had shipped first
						}
					case "decided":
						x.Status, want, off = store.IdeaSaved, store.IdeaSaved, false
					case "another":
						x.SessionName, want, off = idea+"-2", store.IdeaBuilding, false
					}
					return nil
				})
				st.DB.Exec(`DROP TRIGGER nope`)
				if since == "" {
					e.s.ideasTick(e.ctx)
				} else {
					e.s.retryCallOffs()
				}
				i, _, _ := st.GetIdea(idea)
				if called := st.CalledOff(store.Session{ID: "sid-emailbuild", Idea: idea}); i.Status != want || called != off || (i.SessionID == "") != off || (len(liveSessions(live)) == 0) != off {
					t.Fatalf("called off: %v, want %v; it's %+v, live %v", called, off, i, liveSessions(live))
				}
				if len(e.s.callOffs) != 0 {
					t.Errorf("still to be tried: %+v", e.s.callOffs)
				}
			})
		}
	}
	t.Run("decided-again", func(t *testing.T) {
		e, live, _, idea, item, ev := emailBuild(t, "box")
		ev("SessionStart", record.Record{})
		e.s.st.DB.Exec(`CREATE TRIGGER nope BEFORE INSERT ON helper_runs BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
		e.s.Decide(item, Action{Kind: "undo"})
		e.s.st.DB.Exec(`DROP TRIGGER nope`)
		e.s.Decide(item, Action{Kind: "choose", Option: 1})
		if i, _, _ := e.s.st.GetIdea(idea); i.Status != store.IdeaSaved || len(liveSessions(live)) != 0 || len(e.s.callOffs) != 0 {
			t.Fatalf("saved for later instead: %+v, live %v, still to be tried %+v", i, liveSessions(live), e.s.callOffs)
		}
	})
}

// Only the human takes back a go-ahead. An agent that closes the proposal
// (its own builder, say), and a try again from the Ideas page, stop nothing.
func TestOnlyTheHumanCallsOffABuild(t *testing.T) {
	for who, sid := range map[string]string{"its builder": "sid-emailbuild", "another agent": "sid-bystander"} {
		t.Run(strings.ReplaceAll(who, " ", "-"), func(t *testing.T) {
			e, live, _, idea, item, ev := emailBuild(t, "box")
			ev("SessionStart", record.Record{})
			e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: "sid-bystander", Cwd: "/w"})
			e.sendFrom(t, "box", record.Record{Event: "cli.done", SessionID: sid, Done: &record.Done{ItemID: item, Note: "merged; releasing"}})
			if it := mustItem(t, e, item); it.Status != "done" {
				t.Fatalf("setup: %s", it.Status)
			}
			for range 3 {
				e.s.ideasTick(e.ctx)
				e.s.helpTick(e.ctx)
			}
			if i, _, _ := e.s.st.GetIdea(idea); i.Status != store.IdeaBuilding || i.SessionID != "sid-emailbuild" || len(liveSessions(live)) != 1 {
				t.Fatalf("the build you approved: %+v, live %v", i, liveSessions(live))
			}
		})
	}
	t.Run("a saved one tried again", func(t *testing.T) {
		e, _, th := workEnv(t, true)
		st := e.s.st
		idea, _ := st.ThreadIdea(th.ID)
		i, _, _ := st.GetIdea(idea)
		e.s.hold = 0
		e.s.Decide(i.ItemID, Action{Kind: "choose", Option: 1}) // Save for later
		e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: "sid-ordinary1", Cwd: "/w"})
		take := ideaCmd("take", idea)
		take.Event, take.SessionID = "cli.idea", "sid-ordinary1"
		e.sendFrom(t, "box", take)
		i, _ = st.EditIdea(idea, func(x *store.Idea) error { x.Status, x.Error = store.IdeaFailed, "it stopped"; return nil })
		if err := e.s.doIdeaAct(e.ctx, i, "retry"); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			e.s.ideasTick(e.ctx)
		}
		if i, _, _ := st.GetIdea(idea); i.Status != store.IdeaBuilding || i.SessionID != "sid-ordinary1" {
			t.Fatalf("tried again from the Ideas page: %+v", i)
		}
	})
}

// The Ideas page calls off a build that only looks as if it failed, too.
func TestTheIdeasPageCallsOffABuild(t *testing.T) {
	for _, how := range []string{"save", "dismiss"} {
		for _, reported := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s-reported-%v", how, reported), func(t *testing.T) {
				e, live, _, idea, item, ev := emailBuild(t, "box")
				st := e.s.st
				if reported {
					ev("SessionStart", record.Record{})
				}
				i, _, _ := st.GetIdea(idea)
				if err := e.s.doIdeaAct(e.ctx, i, how); err == nil {
					t.Fatal("a build that's running can be put away from here")
				}
				i, _ = st.EditIdea(idea, func(x *store.Idea) error { x.Status, x.Error = store.IdeaFailed, "it stopped"; return nil })
				if err := e.s.doIdeaAct(e.ctx, i, how); err != nil {
					t.Fatal(err)
				}
				off, _, _ := st.GetIdea(idea)
				ev("SessionStart", record.Record{})
				ev("cli.idea", ideaCmd("done", idea))
				now, _, _ := st.GetIdea(idea)
				if len(liveSessions(live)) != 0 || now.SessionID != "" || now.Status != off.Status || off.Status != map[string]string{"save": store.IdeaSaved, "dismiss": store.IdeaDismissed}[how] {
					t.Fatalf("live %v; it was %+v, and it's %+v", liveSessions(live), off, now)
				}
				if sess, ok := e.s.buildSession(mustItem(t, e, item)); ok {
					t.Fatalf("%s counts as the approved build", sess.ID)
				}

				// Undoing something else about the item builds nothing.
				if how == "save" {
					if err := e.s.Decide(item, Action{Kind: "reclassify", Project: "elsewhere"}); err != nil {
						t.Fatal(err)
					}
					if err := e.s.Decide(item, Action{Kind: "undo"}); err != nil {
						t.Fatal(err)
					}
					e.s.startEmailBuilds()
					e.s.placeIdeas(e.ctx)
					if now, _, _ := st.GetIdea(idea); now.Status != store.IdeaSaved || len(liveSessions(live)) != 0 {
						t.Fatalf("undoing a move: %s, live %v", now.Status, liveSessions(live))
					}
				}
			})
		}
	}
}

// Taking back the go-ahead stops a build that says it's done, and it can be
// built again.
func TestABuildThatSaysItsDoneCanBeCalledOff(t *testing.T) {
	e, live, _, idea, item, ev := emailBuild(t, "box")
	st := e.s.st
	ev("SessionStart", record.Record{})
	ev("cli.idea", ideaCmd("done", idea))
	before, _, _ := st.GetIdea(idea)
	if before.Status != store.IdeaBuilt || len(liveSessions(live)) != 1 {
		t.Fatalf("setup: %s, live %v", before.Status, liveSessions(live))
	}
	if err := e.s.Decide(item, Action{Kind: "reopen"}); err != nil {
		t.Fatal(err)
	}
	for mustItem(t, e, item).Status != "open" {
		if err := e.s.Decide(item, Action{Kind: "undo"}); err != nil {
			t.Fatal(err)
		}
	}
	if i, _, _ := st.GetIdea(idea); len(liveSessions(live)) != 0 || i.Status != store.IdeaProposed {
		t.Fatalf("reopened: %s, live %v", i.Status, liveSessions(live))
	}
	if err := e.s.Decide(item, Action{Kind: "choose", Option: 0}); err != nil {
		t.Fatal(err)
	}
	e.s.startEmailBuilds()
	e.s.placeIdeas(e.ctx)
	if l := liveSessions(live); len(l) != 1 || l[0] == before.SessionName {
		t.Fatalf("built again: %v", l)
	}
}

// What counts as the build that was called off: its run, whatever says so,
// and never a blank.
func TestWhatCountsAsCalledOff(t *testing.T) {
	e, _, _, idea, item, ev := emailBuild(t, "box")
	st := e.s.st
	first, _, _ := st.GetIdea(idea)
	if err := e.s.Decide(item, Action{Kind: "undo"}); err != nil { // before it ever reported in
		t.Fatal(err)
	}
	say := func(sid string, env map[string]string, r record.Record) store.Idea {
		r.SessionID, r.Env = sid, env
		e.sendFrom(t, "box", r)
		i, _, _ := st.GetIdea(idea)
		return i
	}
	// An older client doesn't say which run it is.
	if i := say("sid-oldclient", map[string]string{"DOCKET_IDEA": idea}, record.Record{Event: "SessionStart", Cwd: "/w"}); i.SessionID != "" {
		t.Errorf("it took the idea up again: %+v", i)
	}
	// Its command doesn't, but its session has.
	ev("SessionStart", record.Record{})
	done := ideaCmd("done", idea)
	done.Event = "cli.idea"
	if i := say("sid-emailbuild", nil, done); i.Status != store.IdeaProposed {
		t.Errorf("it's %s", i.Status)
	}
	// Someone who gives no session at all isn't it.
	save := ideaCmd("save", idea)
	save.Event = "cli.idea"
	if i := say("", nil, save); i.Status != store.IdeaSaved {
		t.Errorf("saved without a session, it's %s", i.Status)
	}
	// Nor is the next build, once there is one, or one from before docket
	// kept runs, while it's being built.
	old := store.Session{ID: "sid-before01", Idea: idea}
	for status, want := range map[string]string{store.IdeaBuilding: "", store.IdeaProposed: "called off", store.IdeaSaved: "called off", store.IdeaDismissed: "called off", store.IdeaFailed: ""} {
		st.EditIdea(idea, func(x *store.Idea) error { x.Status, x.SessionName = status, first.SessionName+"0"; return nil })
		if got := e.s.movedOn(old); want == "" && got != "" || !strings.Contains(got, want) {
			t.Errorf("%s: a session from before: %q", status, got)
		}
	}
}

// A plan proposed before docket marked them is known by its idea.
func TestAnEmailsPlanFromBeforeStaysWithItsAgent(t *testing.T) {
	e, _, th := workEnv(t, true)
	st := e.s.st
	idea, _ := st.ThreadIdea(th.ID)
	const sid, id = "s-before0001", "dk-before001"
	e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: sid, Cwd: "/w"})
	e.file(t, sid, record.Item{ID: id, Kind: "ask", Title: "A plan", Project: "windward", Options: []string{ProposeBuild, ProposeSave}})
	st.EditIdea(idea, func(x *store.Idea) error { x.SessionID, x.ItemID = sid, id; return nil })
	if st.Get(store.EmailProposal+id) != "" {
		t.Fatal("setup: it's marked")
	}
	for _, x := range e.s.askTargets(mustItem(t, e, id)) {
		if x.Via != store.ViaOwn {
			t.Errorf("offered to %s", x.Via)
		}
	}
	if err := e.s.Decide(id, Action{Kind: "ask", Text: "Is this safe?", To: askNew}); err == nil {
		t.Error("a new agent took it")
	}
}

// ---- what helpers file -----------------------------------------------------------

func TestWhatAHelperFilesIsApart(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", t.TempDir(), "site")
	h := siteHelper(t, e, "dk-apart001", "sid-apart001")
	as := map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run}
	helper := func(r record.Record) { r.SessionID, r.Env = "sid-apart001", as; e.sendFrom(t, "box", r) }
	file := func(id, key string) {
		helper(record.Record{Event: "cli.file", Item: &record.Item{ID: id, Kind: "ask", Title: id, Project: "site", Key: key, Options: []string{"a"}}})
	}
	st.PatchSession("s-apartown", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true)})

	// By key, it closes its own (even answered), and never another's.
	e.file(t, "s-apartown", record.Item{ID: "dk-apart100", Kind: "issue", Title: "x", Project: "site", Key: "k1"})
	done := record.Record{Event: "cli.done", Done: &record.Done{Key: "k1", Project: "site"}}
	helper(done)
	if it := mustItem(t, e, "dk-apart100"); it.Status != "open" {
		t.Errorf("with none of its own, it closed another agent's by its key: %s", it.Status)
	}
	file("dk-apart101", "k1")
	st.DB.Exec(`UPDATE items SET status='delivered' WHERE id='dk-apart101'`)
	helper(done)
	if a, b := mustItem(t, e, "dk-apart100"), mustItem(t, e, "dk-apart101"); a.Status != "open" || b.Status != "done" {
		t.Errorf("another agent's is %s, its own %s", a.Status, b.Status)
	}

	// Filed again, something that wasn't worth it stays off the docket.
	file("dk-apart102", "k2")
	if err := e.s.Decide("dk-apart102", Action{Kind: "noise"}); err != nil {
		t.Fatal(err)
	}
	file("dk-apart103", "k2")
	if it := mustItem(t, e, "dk-apart103"); it.Status != "dismissed" {
		t.Errorf("filed again, it's %s", it.Status)
	}

	// Another agent's id for its item stays its own.
	e.file(t, "s-apartown", record.Item{ID: "dk-apart104", Kind: "issue", Title: "x", Project: "site", Key: "k1"}) // now another name for dk-apart100
	file("dk-apart104", "k3")
	if it, ok, _ := st.ResolveItem("dk-apart104"); !ok || it.ID != "dk-apart100" {
		t.Errorf("another agent's name for its item is now %s", it.ID)
	}

	// And its record line.
	for item, want := range map[string]string{"dk-apart100": "", "dk-apart102": "its/own.md"} {
		helper(record.Record{Event: "cli.add", Payload: []byte(fmt.Sprintf(`{"item_id":%q,"record":"its/own.md"}`, item))})
		if it := mustItem(t, e, item); it.Record != want {
			t.Errorf("%s: its record is %q", item, it.Record)
		}
	}
}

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

// ---- where it runs ---------------------------------------------------------------

// Closing a laptop stops its agents, so it comes last, even for what came
// from it: after an always-on machine, and docket's own clone.
func TestAHelperRunsOnALaptopOnlyIfItHasTo(t *testing.T) {
	e, got, cloneDir, repo := placeEnv(t)
	st := e.s.st
	it := store.Item{ID: "dk-lastlap1", Kind: "issue", Source: "cli", Title: "x", Project: "site", Machine: "mac"}
	st.UpsertItem(it)
	mustAsk(t, e, it.ID, "Q1", askNew)
	e.s.helpTick(e.ctx)
	if len(*got) != 1 || (*got)[0].machine != "box" || !strings.HasPrefix(startDir(t, (*got)[0]), realDir(t, cloneDir)) || len(laptopStarts(t, e)) != 0 {
		t.Fatalf("with its repository to clone: %+v, and on the laptop %v", *got, laptopStarts(t, e))
	}
	for _, want := range []string{"in docket's clone of", repo, "git fetch", "The usual checkout is `mac:/Users/c/site`", "isn't pushed"} {
		if !strings.Contains((*got)[0].prompt, want) {
			t.Errorf("its first message doesn't say %q", want)
		}
	}
	// With no laptop's checkout, it doesn't name one.
	if p := e.s.helpPrompt(it, store.Helper{ID: "help-x"}, spot{m: e.m, dir: "/d", kind: "clone", remote: "r"}, nil, nil); strings.Contains(p, "usual checkout") {
		t.Error("it names a checkout there isn't")
	}

	st.SetDir("box", "/srv/site", "site")
	if sp, away, err := e.s.helperSpot(e.ctx, it, nil); err != nil || away != "" || sp.m.Name != "box" || sp.dir != "/srv/site" {
		t.Errorf("with a folder on an always-on machine: %+v %q %v", sp, away, err)
	}

	st.SetDir("mac", "/Users/c/app", "app") // nothing to clone
	it.Project = "app"
	if sp, away, err := e.s.helperSpot(e.ctx, it, nil); err != nil || away != "" || sp.m.Name != "mac" {
		t.Errorf("with only the laptop: %+v %q %v", sp, away, err)
	}
	asleep(e)
	if _, away, err := e.s.helperSpot(e.ctx, it, nil); err != nil || away != "mac" {
		t.Errorf("with only the laptop, asleep: %q %v", away, err)
	}
}

// Ideas and helpers are placed by different loops, which can need the same
// clone at once. They get the same one, and neither fails or touches it
// while the other does.
func TestACloneIsMadeOnceHoweverManyNeedIt(t *testing.T) {
	e, _, cloneDir, repo := placeEnv(t)
	busy := filepath.Join(t.TempDir(), "busy")
	log := wrapGit(t, `case "$*" in
*" fetch "*|clone*) mkdir '`+busy+`' 2>/dev/null || echo "two at once" >> '`+busy+`.log'; sleep 0.3; rmdir '`+busy+`' 2>/dev/null ;;
esac`)
	for _, round := range []string{"made", "updated"} {
		type result struct {
			dir string
			err error
		}
		got := make(chan result)
		for range 3 {
			go func() {
				dir, err := e.s.ensureClone(e.ctx, e.m, "site", repo)
				got <- result{dir, err}
			}()
		}
		for range 3 {
			if r := <-got; r.err != nil || r.dir != filepath.Join(realDir(t, cloneDir), "site") {
				t.Errorf("%s: %q, %v", round, r.dir, r.err)
			}
		}
	}
	if b, err := os.ReadFile(busy + ".log"); err == nil {
		t.Errorf("git ran on it twice at once:\n%s", b)
	}
	cmds, _ := os.ReadFile(log)
	if n := strings.Count(string(cmds), "clone -q"); n != 1 {
		t.Errorf("cloned %d times", n)
	}
	if dirs, _ := os.ReadDir(cloneDir); len(dirs) != 1 {
		t.Errorf("%d folders", len(dirs))
	}

	// Stopping docket doesn't wait for one that's under way.
	e.s.cloning <- struct{}{}
	ctx, cancel := context.WithTimeout(e.ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := e.s.ensureClone(ctx, e.m, "site", repo); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("stopped while it waits: %v", err)
	}
}

// Stopping docket while it's finding somewhere to run fails nothing.
func TestShuttingDownKeepsAQuestionQueued(t *testing.T) {
	e, got, _, _ := placeEnv(t)
	st := e.s.st
	st.UpsertItem(store.Item{ID: "dk-shutting", Kind: "issue", Source: "cli", Title: "x", Project: "site"})
	mustAsk(t, e, "dk-shutting", "Q1", askNew)
	ctx, cancel := context.WithCancel(e.ctx)
	cancel() // (mid-clone, which then fails)
	e.s.placeHelper(ctx, onlyHelper(t, e, "dk-shutting"))
	h, q := onlyHelper(t, e, "dk-shutting"), qByText(t, e, "dk-shutting", "Q1")
	if h.Status != store.HelpQueued || q.Status == store.AskFailed || len(*got) != 0 {
		t.Fatalf("it's %s (%s), the question %s, and %d started", h.Status, h.Error, q.Status, len(*got))
	}
	e.s.helpTick(e.ctx)
	if len(*got) != 1 {
		t.Fatalf("once it's back, %d started", len(*got))
	}
}

// ---- calling work off ------------------------------------------------------------

func theIdea(t *testing.T, e *env, id string) store.Idea {
	t.Helper()
	i, ok, err := e.s.st.GetIdea(id)
	if !ok || err != nil {
		t.Fatal(id, err)
	}
	return i
}

// An ordinary agent that took up a saved plan only loses the idea when the
// human takes that back. Its other work goes on.
func TestCallingOffLeavesOrdinaryAgentsAlone(t *testing.T) {
	for how, undo := range map[string][2]Action{
		"save, undo":    {{Kind: "choose", Option: 1}, {Kind: "undo"}},
		"stash, reopen": {{Kind: "stash"}, {Kind: "reopen"}},
		"save, dismiss": {{Kind: "choose", Option: 1}, {Kind: "dismiss"}},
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

// It's one step: when it can't all be recorded, nothing is, and the human is
// told. Undoing or reopening it, and doing it again, then works.
func TestACallOffThatCantBeRecordedSaysSo(t *testing.T) {
	for how, again := range map[string]Action{"undo": {Kind: "dismiss"}, "dismiss": {Kind: "undo"}, "done": {Kind: "reopen"}, "stash": {Kind: "reopen"}} {
		t.Run(how, func(t *testing.T) {
			e, live, _, idea, item, ev := emailBuild(t, "box")
			st := e.s.st
			ev("SessionStart", record.Record{})
			st.DB.Exec(`CREATE TRIGGER nope BEFORE INSERT ON helper_runs BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
			if err := e.s.Decide(item, Action{Kind: how}); err == nil || !strings.Contains(err.Error(), "still be running") || !strings.Contains(err.Error(), "disk full") {
				t.Errorf("it says %v", err)
			}
			for range 3 {
				e.s.ideasTick(e.ctx)
			}
			if i := theIdea(t, e, idea); i.Status != store.IdeaBuilding || i.SessionID != "sid-emailbuild" || len(liveSessions(live)) != 1 {
				t.Fatalf("half of it was done: %+v, live %v", i, liveSessions(live))
			}
			st.DB.Exec(`DROP TRIGGER nope`)
			for _, a := range []Action{again, {Kind: how}} {
				if err := e.s.Decide(item, a); err != nil && len(liveSessions(live)) != 0 {
					t.Fatalf("%s: %v", a.Kind, err)
				}
			}
			if i := theIdea(t, e, idea); i.Status == store.IdeaBuilding || len(liveSessions(live)) != 0 || !st.CalledOff(store.Session{ID: "sid-emailbuild", Idea: idea}) {
				t.Fatalf("done again: %+v, live %v", i, liveSessions(live))
			}
		})
	}
}

// Every build started on the go-ahead is stopped, on its own machine,
// whoever has the idea by then. An agent that took it up only loses it.
func TestABuildIsStoppedWhoeverHasTheIdea(t *testing.T) {
	for _, how := range []string{"undo", "dismiss", "stash"} {
		for _, reported := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s-reported-%v", how, reported), func(t *testing.T) {
				e, live, ctl, idea, item, ev := emailBuild(t, "lab")
				st := e.s.st
				if reported {
					ev("SessionStart", record.Record{})
					ev("cli.file", record.Record{Item: &record.Item{ID: "dk-oldbuild", Kind: "ask", Title: "Which login?", Project: "windward", Options: []string{"a", "b"}}})
				}
				st.EditIdea(idea, func(x *store.Idea) error { x.Status, x.Error = store.IdeaFailed, "it looked that way"; return nil })
				e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: "sid-ordinary1", Cwd: "/w"})
				take := ideaCmd("take", idea)
				take.Event, take.SessionID = "cli.idea", "sid-ordinary1"
				e.sendFrom(t, "box", take)
				if i := theIdea(t, e, idea); i.SessionID != "sid-ordinary1" || i.Machine != "box" || len(liveSessions(live)) != 1 {
					t.Fatalf("setup: %+v, live %v", i, liveSessions(live))
				}
				if err := e.s.Decide(item, Action{Kind: how}); err != nil {
					t.Fatal(err)
				}
				off := theIdea(t, e, idea)
				if l := liveSessions(live); len(l) != 0 || off.SessionID != "" || !strings.Contains(readF(ctl, "ssh.log"), "'stop'") {
					t.Fatalf("live %v; %+v", l, off)
				}
				for range 3 {
					ageAll(e, 61)
					e.s.stopRuns(e.ctx)
				}
				ev("SessionStart", record.Record{})
				ev("UserPromptSubmit", record.Record{})
				ev("cli.idea", ideaCmd("done", idea))
				if i := theIdea(t, e, idea); i.SessionID != "" || i.Status != off.Status {
					t.Fatalf("it has the idea again: %+v", i)
				}
				if sess, _, _ := st.GetSession("sid-ordinary1"); sess.State == "ended" || st.CalledOff(store.Session{ID: "sid-ordinary1", Idea: idea}) {
					t.Error("the agent that took it up was called off too")
				}
				if reported { // nor does an answer to what it asked resume it
					st.PatchSession("sid-emailbuild", store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(1), Cwd: store.Str("/w")})
					if err := e.s.Decide("dk-oldbuild", Action{Kind: "choose", Option: 0}); err != nil {
						t.Fatal(err)
					}
					e.s.deliverAll(e.ctx)
					if ds, _ := st.ItemDeliveries("dk-oldbuild"); ds[0].Status != "dropped" || len(liveSessions(live)) != 0 {
						t.Fatalf("its answer is %s, live %v", ds[0].Status, liveSessions(live))
					}
				}
			})
		}
	}
}

// researched is an email's idea saved for later, then researched from the
// Ideas page, whose session has proposed its own plan (dk-itsplan1) and
// asked something else (dk-itsask01).
func researched(t *testing.T) (e *env, live, idea, sid string) {
	t.Helper()
	live, _ = fakeBins(t)
	e, _, th := workEnv(t, true)
	dir := t.TempDir()
	e.s.st.SetDir("box", dir, "windward")
	e.s.hold = 0
	idea, _ = e.s.st.ThreadIdea(th.ID)
	if err := e.s.Decide(theIdea(t, e, idea).ItemID, Action{Kind: "choose", Option: 1}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.doIdeaAct(e.ctx, theIdea(t, e, idea), "research"); err != nil {
		t.Fatal(err)
	}
	e.s.placeIdeas(e.ctx)
	sid = "sid-research1"
	env := map[string]string{"DOCKET_IDEA": idea, "DOCKET_RUN": theIdea(t, e, idea).SessionName}
	send := func(r record.Record) { r.SessionID, r.Cwd, r.Env = sid, dir, env; e.sendFrom(t, "box", r) }
	send(record.Record{Event: "SessionStart"})
	send(record.Record{Event: "cli.file", Item: &record.Item{ID: "dk-itsplan1", Kind: "ask", Title: "Its plan", Project: "windward", Idea: idea, Options: []string{ProposeBuild, ProposeSave}}})
	send(record.Record{Event: "cli.file", Item: &record.Item{ID: "dk-itsask01", Kind: "ask", Title: "Which login?", Project: "windward", Options: []string{"a", "b"}}})
	if i := theIdea(t, e, idea); i.ItemID != "dk-itsplan1" || i.SessionID != sid || i.Status != store.IdeaProposed || len(liveSessions(live)) != 1 {
		t.Fatalf("setup: %+v, live %v", i, liveSessions(live))
	}
	return
}

// Only a build of docket's own proposal is called off. Research, and the
// plan it led to, go on as they would for any idea, whatever's pressed.
func TestResearchIsntCalledOff(t *testing.T) {
	act := func(t *testing.T, e *env, idea, how string) {
		t.Helper()
		if err := e.s.doIdeaAct(e.ctx, theIdea(t, e, idea), how); err != nil {
			t.Fatalf("%s on the Ideas page: %v", how, err)
		}
	}
	decide := func(t *testing.T, e *env, item string, a Action) {
		t.Helper()
		if err := e.s.Decide(item, a); err != nil {
			t.Fatalf("%s on %s: %v", a.Kind, item, err)
		}
	}
	delivered := func(t *testing.T, e *env, item, text string) {
		t.Helper()
		e.s.deliverAll(e.ctx)
		ds, _ := e.s.st.ItemDeliveries(item)
		for _, d := range ds {
			if strings.Contains(d.Text, text) && d.Status != "dropped" {
				return
			}
		}
		t.Fatalf("%q didn't reach it: %+v", text, ds)
	}
	for _, c := range [][2]string{{"dismiss", "save"}, {"stash", "dismiss"}} {
		t.Run("its plan, put away twice, then built/"+c[0]+"-"+c[1], func(t *testing.T) {
			e, live, idea, sid := researched(t)
			decide(t, e, "dk-itsplan1", Action{Kind: c[0]})
			act(t, e, idea, c[1])
			decide(t, e, "dk-itsplan1", Action{Kind: "reopen"})
			decide(t, e, "dk-itsplan1", Action{Kind: "choose", Option: 0})
			delivered(t, e, "dk-itsplan1", ProposeBuild)
			if i := theIdea(t, e, idea); i.Status != store.IdeaBuilding || i.SessionID != sid || len(liveSessions(live)) != 1 {
				t.Fatalf("%+v, live %v", i, liveSessions(live))
			}
		})
	}
	// Nor a build that brought its own plan, once that's what the idea is on.
	for _, c := range [][2]string{{"dismiss", "save"}, {"stash", "dismiss"}} {
		t.Run("a build's own plan/"+c[0]+"-"+c[1], func(t *testing.T) {
			e, live, _, idea, _, ev := emailBuild(t, "box")
			ev("SessionStart", record.Record{})
			ev("cli.file", record.Record{Item: &record.Item{ID: "dk-itsplan1", Kind: "ask", Title: "Its plan", Project: "windward", Idea: idea, Options: []string{ProposeBuild, ProposeSave}}})
			if i := theIdea(t, e, idea); i.ItemID != "dk-itsplan1" || i.Status != store.IdeaProposed {
				t.Fatalf("setup: %+v", i)
			}
			decide(t, e, "dk-itsplan1", Action{Kind: c[0]})
			act(t, e, idea, c[1])
			decide(t, e, "dk-itsplan1", Action{Kind: "reopen"})
			decide(t, e, "dk-itsplan1", Action{Kind: "choose", Option: 0})
			delivered(t, e, "dk-itsplan1", ProposeBuild)
			if i := theIdea(t, e, idea); i.Status != store.IdeaBuilding || i.SessionID != "sid-emailbuild" || len(liveSessions(live)) != 1 {
				t.Fatalf("%+v, live %v", i, liveSessions(live))
			}
		})
	}
	t.Run("researched again, and not after all", func(t *testing.T) {
		e, live, idea, _ := researched(t)
		decide(t, e, "dk-itsplan1", Action{Kind: "choose", Option: 1})
		act(t, e, idea, "research")
		act(t, e, idea, "save")
		decide(t, e, "dk-itsask01", Action{Kind: "choose", Option: 0})
		delivered(t, e, "dk-itsask01", "Chose")
		if len(liveSessions(live)) != 1 {
			t.Fatalf("live %v", liveSessions(live))
		}
	})
	t.Run("its build looked as if it failed", func(t *testing.T) {
		e, live, idea, sid := researched(t)
		decide(t, e, "dk-itsplan1", Action{Kind: "choose", Option: 0})
		e.s.st.EditIdea(idea, func(x *store.Idea) error { x.Status = store.IdeaFailed; return nil })
		act(t, e, idea, "dismiss")
		decide(t, e, "dk-itsplan1", Action{Kind: "reopen"})
		decide(t, e, "dk-itsask01", Action{Kind: "choose", Option: 0})
		delivered(t, e, "dk-itsask01", "Chose")
		if i := theIdea(t, e, idea); i.SessionID != sid || len(liveSessions(live)) != 1 {
			t.Fatalf("%+v, live %v", i, liveSessions(live))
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
				if len(liveSessions(live)) != 0 || now.SessionID != off.SessionID || reported != (off.SessionID != "") || now.Status != off.Status || off.Status != map[string]string{"save": store.IdeaSaved, "dismiss": store.IdeaDismissed}[how] {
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

// An agent can say it has shipped, and go on working. Taking back the
// go-ahead stops it. But what shipped stays that way, whatever's done with
// its proposal after that (the reply to the email says what became of it),
// and it's only built again if the human says so again.
func TestShippedWorkStaysShipped(t *testing.T) {
	setup := func(t *testing.T) (e *env, live, idea, item string, ev func(string, record.Record)) {
		e, live, _, idea, item, ev = emailBuild(t, "box")
		ev("SessionStart", record.Record{})
		ev("cli.idea", ideaCmd("done", idea))
		if i := theIdea(t, e, idea); i.Status != store.IdeaBuilt || len(liveSessions(live)) != 1 {
			t.Fatalf("setup: %+v, live %v", i, liveSessions(live))
		}
		if err := e.s.Decide(item, Action{Kind: "reopen"}); err != nil {
			t.Fatal(err)
		}
		if i := theIdea(t, e, idea); mustItem(t, e, item).Status != "open" || i.Status != store.IdeaBuilt || len(liveSessions(live)) != 0 {
			t.Fatalf("reopened: %s, %+v, live %v", mustItem(t, e, item).Status, i, liveSessions(live))
		}
		// (It still has its answer, but it isn't who to ask any more.)
		if sess, ok := e.s.buildSession(mustItem(t, e, item)); ok {
			t.Errorf("%s counts as the approved build", sess.ID)
		}
		e.s.st.DB.Exec(`UPDATE ideas SET ended_at=ended_at-60`)
		return
	}
	for _, then := range []Action{{Kind: "undo"}, {Kind: "done"}, {Kind: "dismiss"}, {Kind: "stash"}, {Kind: "choose", Option: 1}} {
		t.Run(then.Kind, func(t *testing.T) {
			e, live, idea, item, _ := setup(t)
			if err := e.s.Decide(item, then); err != nil {
				t.Fatal(err)
			}
			e.s.startEmailBuilds()
			e.s.placeIdeas(e.ctx)
			if i := theIdea(t, e, idea); i.Status != store.IdeaBuilt || len(liveSessions(live)) != 0 {
				t.Fatalf("%+v, live %v", i, liveSessions(live))
			}
		})
	}
	t.Run("built again", func(t *testing.T) {
		e, live, idea, item, ev := setup(t)
		was := theIdea(t, e, idea)
		if err := e.s.Decide(item, Action{Kind: "choose", Option: 0}); err != nil {
			t.Fatal(err)
		}
		e.s.hold = time.Minute // the Undo window
		e.s.startEmailBuilds()
		if i := theIdea(t, e, idea); i.Status != store.IdeaBuilt {
			t.Fatalf("in the Undo window: %+v", i)
		}
		e.s.hold = 0
		for range 2 {
			e.s.startEmailBuilds()
			e.s.placeIdeas(e.ctx)
		}
		i := theIdea(t, e, idea)
		if l := liveSessions(live); len(l) != 1 || l[0] == was.SessionName || i.SessionName != l[0] || i.Status != store.IdeaStarting {
			t.Fatalf("built again: %+v, live %v", i, l)
		}
		ev("SessionStart", record.Record{}) // the first one
		if i := theIdea(t, e, idea); i.SessionID != "" {
			t.Fatalf("the first one has it: %+v", i)
		}
		if err := e.s.Decide(item, Action{Kind: "undo"}); err != nil {
			t.Fatal(err)
		}
		if i := theIdea(t, e, idea); i.Status != store.IdeaProposed || len(liveSessions(live)) != 0 {
			t.Fatalf("undone: %+v, live %v", i, liveSessions(live))
		}
	})
	t.Run("just shipped", func(t *testing.T) { // its item is only then closed
		e, live, _, idea, item, ev := emailBuild(t, "box")
		ev("SessionStart", record.Record{})
		e.s.st.EditIdea(idea, func(x *store.Idea) error { x.Status = store.IdeaBuilt; return nil })
		e.s.startEmailBuilds()
		e.s.placeIdeas(e.ctx)
		if i := theIdea(t, e, idea); i.Status != store.IdeaBuilt || len(liveSessions(live)) != 1 || mustItem(t, e, item).Status != "answered" {
			t.Fatalf("%+v, live %v", i, liveSessions(live))
		}
	})
}

// An Undo that comes just before a build is queued wins.
func TestAnUndoneBuildIsntQueued(t *testing.T) {
	e, _, th := workEnv(t, true)
	st := e.s.st
	e.s.hold = 0
	idea, _ := st.ThreadIdea(th.ID)
	i := theIdea(t, e, idea)
	if err := e.s.Decide(i.ItemID, Action{Kind: "choose", Option: 0}); err != nil {
		t.Fatal(err)
	}
	approved := mustItem(t, e, i.ItemID)
	for _, a := range []Action{{Kind: "undo"}, {Kind: "choose", Option: 1}} {
		if err := e.s.Decide(i.ItemID, a); err != nil {
			t.Fatal(err)
		}
		// (The second answer comes in the same second as the first.)
		st.DB.Exec(`UPDATE items SET answered_at=? WHERE id=? AND status='answered'`, approved.AnsweredAt, i.ItemID)
		st.QueueBuild(theIdea(t, e, idea), approved)
		if now := theIdea(t, e, idea); now.Status == store.IdeaQueued {
			t.Fatalf("after %s: %+v", a.Kind, now)
		}
	}
	// Nor is one whose idea has moved on.
	e.s.Decide(i.ItemID, Action{Kind: "undo"})
	e.s.Decide(i.ItemID, Action{Kind: "choose", Option: 0})
	then := theIdea(t, e, idea)
	for what, edit := range map[string]func(*store.Idea){
		"saved":     func(x *store.Idea) { x.Status = store.IdeaSaved },
		"an agent":  func(x *store.Idea) { x.SessionID = "s-someone01" },
		"its plan":  func(x *store.Idea) { x.ItemID = "dk-itsplan1" },
		"as it was": func(*store.Idea) {},
	} {
		st.EditIdea(idea, func(x *store.Idea) error {
			x.Status, x.SessionID, x.ItemID = then.Status, then.SessionID, then.ItemID
			edit(x)
			return nil
		})
		st.QueueBuild(then, mustItem(t, e, i.ItemID))
		if now := theIdea(t, e, idea); (now.Status == store.IdeaQueued) != (what == "as it was") {
			t.Errorf("%s: %+v", what, now)
		}
	}
}

// What counts as the build that was called off: its run, whatever says so,
// and never a blank.
func TestWhatCountsAsCalledOff(t *testing.T) {
	e, _, _, idea, item, ev := emailBuild(t, "box")
	st := e.s.st
	if err := e.s.Decide(item, Action{Kind: "undo"}); err != nil { // before it ever reported in
		t.Fatal(err)
	}
	say := func(sid string, env map[string]string, r record.Record) store.Idea {
		r.SessionID, r.Env = sid, env
		e.sendFrom(t, "box", r)
		i, _, _ := st.GetIdea(idea)
		return i
	}
	// An older client doesn't say which run it is, so it's the one that was
	// current when it first reported in.
	older := map[string]string{"DOCKET_IDEA": idea}
	if i := say("sid-oldclient", older, record.Record{Event: "SessionStart", Cwd: "/w"}); i.SessionID != "" {
		t.Errorf("it took the idea up again: %+v", i)
	}
	if !st.CalledOff(store.Session{ID: "sid-oldclient", Idea: idea}) {
		t.Error("it doesn't count as called off")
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
	// Nor is the next build, whichever its client. The first still is.
	if err := e.s.doIdeaAct(e.ctx, theIdea(t, e, idea), "build"); err != nil {
		t.Fatal(err)
	}
	e.s.placeIdeas(e.ctx)
	if i := say("sid-oldclient", older, record.Record{Event: "UserPromptSubmit", Cwd: "/w"}); i.SessionID != "" {
		t.Errorf("the first has the next one's idea: %+v", i)
	}
	if i := say("sid-nextbuild", older, record.Record{Event: "SessionStart", Cwd: "/w"}); i.SessionID != "sid-nextbuild" || st.CalledOff(store.Session{ID: "sid-nextbuild", Idea: idea}) {
		t.Errorf("the next one doesn't: %+v", i)
	}
	if st.CalledOff(store.Session{ID: "sid-unknown01", Idea: idea}) || st.CalledOff(store.Session{Idea: idea}) {
		t.Error("what docket knows nothing about counts as called off")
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

// A plan for an email's idea stays with its agent even if docket doesn't
// link it: its session was called off, or only answers questions. So does
// one from before docket marked them, once another replaces it.
func TestAnEmailsPlanStaysWithItsAgentLinkedOrNot(t *testing.T) {
	offered := func(e *env, id string) (out string) {
		for _, x := range e.s.askTargets(mustItem(t, e, id)) {
			out += x.Via + " "
		}
		return out
	}
	refused := func(t *testing.T, e *env, id string) {
		t.Helper()
		if err := e.s.Decide(id, Action{Kind: "ask", Text: "Is this safe?", To: askNew}); err == nil {
			t.Error("a new agent took it")
		}
	}
	for _, how := range []string{"undo", "dismiss", "stash"} {
		t.Run("called-off-"+how, func(t *testing.T) {
			e, _, _, idea, item, ev := emailBuild(t, "box")
			ev("SessionStart", record.Record{})
			ev("cli.file", record.Record{Item: &record.Item{ID: "dk-itsask01", Kind: "ask", Title: "Which login?", Project: "windward"}})
			if err := e.s.Decide(item, Action{Kind: how}); err != nil {
				t.Fatal(err)
			}
			ev("cli.file", record.Record{Item: &record.Item{ID: "dk-itsplan1", Kind: "ask", Title: "A plan", Project: "windward", Idea: idea, Options: []string{ProposeBuild, ProposeSave}}})
			if theIdea(t, e, idea).ItemID == "dk-itsplan1" {
				t.Fatal("setup: it's linked")
			}
			// Nothing reaches its session, so that isn't offered either.
			if got := offered(e, "dk-itsplan1"); got != "" {
				t.Errorf("its plan is offered to %s", got)
			}
			refused(t, e, "dk-itsplan1")
			if got := offered(e, "dk-itsask01"); got != askNew+" " {
				t.Errorf("what else it filed is offered to %s", got)
			}
		})
	}
	t.Run("a helper's", func(t *testing.T) {
		e, _, th := workEnv(t, true)
		st := e.s.st
		e.captureStarts()
		st.SetDir("box", t.TempDir(), "site")
		idea, _ := st.ThreadIdea(th.ID)
		h := siteHelper(t, e, "dk-planhelp", "sid-planhelp")
		e.sendFrom(t, "box", record.Record{Event: "cli.file", SessionID: "sid-planhelp", Env: map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run},
			Item: &record.Item{ID: "dk-itsplan1", Kind: "ask", Title: "A plan", Project: "windward", Idea: idea, Options: []string{ProposeBuild, ProposeSave}}})
		refused(t, e, "dk-itsplan1")
	})
	t.Run("replaced", func(t *testing.T) {
		e, _, idea, _ := researched(t)
		e.s.st.DB.Exec(`DELETE FROM kv WHERE k LIKE 'email-proposal:%'`) // it's from before
		e.s.st.Set(store.ClosedBy+"dk-itsplan1", "help-aaaaaaaa")        // another agent closed it once
		e.sendFrom(t, "box", record.Record{Event: "cli.file", SessionID: "sid-another01", Cwd: "/w",
			Item: &record.Item{ID: "dk-itsplan2", Kind: "ask", Title: "Another plan", Project: "windward", Idea: idea, Options: []string{ProposeBuild, ProposeSave}}})
		if it := mustItem(t, e, "dk-itsplan1"); it.Status != "done" || theIdea(t, e, idea).ItemID != "dk-itsplan2" {
			t.Fatalf("setup: %s", it.Status)
		}
		if by := e.s.st.Get(store.ClosedBy + "dk-itsplan1"); by != "" {
			t.Errorf("closed by its own idea's next plan, and %s still gets the blame", by)
		}
		refused(t, e, "dk-itsplan1")
	})
}

// A question for the agent that filed an item fails if docket gives up on
// getting it there, unless it got there. A helper's goes to its next run.
func TestAQuestionThatCantGetThereFails(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	for n, c := range []struct{ via, had, want string }{
		{store.ViaOwn, "", store.AskFailed},
		{store.ViaOwn, " sid-x ", store.AskSent},
		{"help-aaaaaaaa", "", store.AskSent},
	} {
		id := fmt.Sprintf("dk-cantget%d", n)
		st.UpsertItem(store.Item{ID: id, Kind: "issue", Source: "cli", Title: "x", Project: "site"})
		st.AddDelivery(store.Delivery{ID: "dl-" + id, ItemID: id, Machine: "gone", SessionID: "sid-x", Nonce: "n", Text: "t", Kind: "ask", TalkID: "ask-" + id})
		st.AddTalk(store.Talk{ID: "ask-" + id, ItemID: id, Who: "you", Via: c.via, Text: "Q", SessionID: "sid-x", Machine: "gone", DeliveryID: "dl-" + id, Had: c.had, Status: store.AskSent, SentAt: time.Now().Unix()})
	}
	for n := range 3 {
		if err := st.DeliveryDropped(fmt.Sprintf("dl-dk-cantget%d", n), "docket has moved on"); err != nil {
			t.Fatal(err)
		}
	}
	for n, want := range []string{store.AskFailed, store.AskSent, store.AskSent} {
		id := fmt.Sprintf("dk-cantget%d", n)
		q, _ := st.GetTalk("ask-" + id)
		if d, _ := st.GetDelivery("dl-" + id); d.Status != "dropped" || q.Status != want || want == store.AskFailed && q.Error != "docket has moved on" {
			t.Errorf("%s: its message is %s, and it's %s %q, want %s", q.Via, d.Status, q.Status, q.Error, want)
		}
	}
}

// A start or resume whose result got lost could still bring its session up,
// even if a later try certainly didn't.
func TestALaterTryDoesntSettleAnEarlierOne(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", t.TempDir(), "site")
	h := siteHelper(t, e, "dk-earlier1", "sid-earlier1")
	st.RaiseRun(h.Run) // lost
	st.RaiseRun(h.Run)
	st.RaiseOver(h.Run) // certain
	st.StopRun(h.Run, false)
	run, _ := st.GetRun(h.Run)
	if st.StopTried(run, store.StopDone); run.RaisedAt == 0 {
		t.Error("the earlier one is forgotten")
	}
	if run, _ = st.GetRun(h.Run); run.State != store.RunStop {
		t.Fatalf("it's %s", run.State)
	}
	ageAll(e, 6*60)
	run, _ = st.GetRun(h.Run)
	st.StopTried(run, store.StopDone)
	if run, _ = st.GetRun(h.Run); run.State != store.RunStopped {
		t.Fatalf("5 minutes later it's %s", run.State)
	}
}

// If the clock is set back, waits start over instead of not counting.
func TestAClockSetBackDoesntHoldUpWaits(t *testing.T) {
	e := newEnv(t, askCfg)
	e.s.noteReach()
	e.s.st.Set(reachKey+"box", fmt.Sprint(time.Now().Add(5*time.Hour).Unix()))
	e.s.noteReach()
	if w := e.s.waited(e.m, 0); w < 0 {
		t.Fatalf("waited %v", w)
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

	// An item nobody's known to have filed isn't a helper's, even if a
	// record doesn't say which session it's from.
	st.UpsertItem(store.Item{ID: "dk-apart105", Kind: "issue", Source: "cli", Title: "Nobody's", Project: "site"})
	for _, r := range []record.Record{
		{Event: "cli.file", Item: &record.Item{ID: "dk-apart105", Kind: "issue", Title: "Mine", Project: "site",
			Evidence: []record.Evidence{{SHA256: strings.Repeat("a", 64), Name: "a.png", Mime: "image/png"}}}},
		{Event: "cli.add", Payload: []byte(`{"item_id":"dk-apart105","record":"its/own.md"}`)},
	} {
		r.Env = as
		e.sendFrom(t, "box", r)
	}
	files, _ := st.Evidence("dk-apart105")
	if it := mustItem(t, e, "dk-apart105"); it.Title != "Nobody's" || it.Record != "" || len(files) != 0 {
		t.Errorf("a helper changed it: %q, record %q, %d files", it.Title, it.Record, len(files))
	}

	// Sessions that only say they're helpers are apart from each other too.
	claims := func(sid string, r record.Record) {
		r.SessionID, r.Env = sid, map[string]string{"DOCKET_HELP": "help-nosuch00"}
		e.sendFrom(t, "box", r)
	}
	for n, sid := range []string{"sid-claims01", "sid-claims02"} {
		claims(sid, record.Record{Event: "cli.file", Item: &record.Item{ID: fmt.Sprintf("dk-apart11%d", n), Kind: "ask", Title: sid, Project: "site", Key: "k9"}})
	}
	claims("sid-claims02", record.Record{Event: "cli.done", Done: &record.Done{Key: "k9", Project: "site"}})
	if a, b := mustItem(t, e, "dk-apart110"), mustItem(t, e, "dk-apart111"); a.Title != "sid-claims01" || a.Status != "open" || b.Status != "done" {
		t.Errorf("one is %q, %s, and the other %s", a.Title, a.Status, b.Status)
	}

	// And its record line.
	for item, want := range map[string]string{"dk-apart100": "", "dk-apart102": "its/own.md"} {
		helper(record.Record{Event: "cli.add", Payload: []byte(fmt.Sprintf(`{"item_id":%q,"record":"its/own.md"}`, item))})
		if it := mustItem(t, e, item); it.Record != want {
			t.Errorf("%s: its record is %q", item, it.Record)
		}
	}
}

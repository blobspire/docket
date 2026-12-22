package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/store"
)

// How long docket waits for things, what it takes a failure or a stop to
// mean, and who gets what once it has moved on.

// macHelper is a helper up on the laptop that has answered Q1.
func macHelper(t *testing.T, e *env, item, sid string) store.Helper {
	t.Helper()
	st := e.s.st
	st.SetDir("mac", "/Users/c/app", "app")
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: item, Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, item, "Q1", "")
	e.s.helpTick(e.ctx)
	r := syncMac(t, e, nil)
	ok, _ := json.Marshal(map[string]any{"start_id": r.Starts[0].ID, "ok": true})
	syncMac(t, e, []record.Record{{Event: "session.started", Payload: ok}})
	e.reportIn(t, onlyHelper(t, e, item), sid)
	e.says(t, "mac", sid, item, "A1", nil)
	st.PatchSession(sid, store.SessionPatch{State: store.Str("idle"), HasPlugin: store.Bool(true)})
	return onlyHelper(t, e, item)
}

// asleep puts the laptop to sleep.
func asleep(e *env) { e.s.st.DB.Exec(`UPDATE machines SET last_seen_at=last_seen_at-600`) }

// A wait starts over when its machine is back in touch, however long it was
// away. Then it's as long as ever.
func TestTimeOutOfTouchDoesntCount(t *testing.T) {
	t.Run("unread-on-a-laptop", func(t *testing.T) {
		fakeBins(t)
		e := newEnv(t, askCfg)
		h := macHelper(t, e, "dk-touch001", "sid-touch001")
		asleep(e)
		mustAsk(t, e, "dk-touch001", "Q2", h.ID)
		for range 8 {
			e.s.helpTick(e.ctx)
			ageAll(e, 3600)
		}
		for _, min := range []int{0, 20, 9} { // since it woke: 0, 20 and 29 minutes
			ageAll(e, min*60)
			syncMac(t, e, nil)
			e.s.helpTick(e.ctx)
			if q := qByText(t, e, "dk-touch001", "Q2"); q.Status != store.AskSent {
				t.Fatalf("%d minutes on: %s %q", min, q.Status, q.Error)
			}
		}
		ageAll(e, 2*60)
		syncMac(t, e, nil)
		e.s.helpTick(e.ctx)
		if q := qByText(t, e, "dk-touch001", "Q2"); q.Status != store.AskFailed || q.Error != "the agent hasn't read it" {
			t.Fatalf("half an hour after it woke: %s %q", q.Status, q.Error)
		}
	})
	t.Run("unread-out-of-reach", func(t *testing.T) {
		_, ctl := fakeLab(t)
		e := newEnv(t, askCfg)
		st := e.s.st
		st.SetDir("lab", "/lab/site", "site")
		const item, sid = "dk-touch002", "sid-touch002"
		st.UpsertItem(store.Item{ID: item, Kind: "issue", Source: "cli", Title: item, Project: "site", Machine: "lab"})
		mustAsk(t, e, item, "Q1", "")
		e.s.helpTick(e.ctx)
		h := onlyHelper(t, e, item)
		e.reportIn(t, h, sid)
		e.says(t, "lab", sid, item, "A1", nil)
		st.PatchSession(sid, store.SessionPatch{State: store.Str("idle"), Cwd: store.Str("/lab/site")})
		touch(ctl, "down", "")
		st.MachineError("lab", "ssh: connect to host lab-host port 22: Operation timed out")
		mustAsk(t, e, item, "Q2", h.ID)
		e.s.followTick(e.ctx)
		for range 5 {
			e.s.deliverAll(e.ctx)
			e.s.helpTick(e.ctx)
			ageAll(e, 3600)
		}
		os.Remove(filepath.Join(ctl, "down"))
		st.MachineSeen("lab")
		e.s.helpTick(e.ctx)
		e.s.deliverAll(e.ctx)
		if q := qByText(t, e, item, "Q2"); q.Status != store.AskSent || !strings.Contains(readF(ctl, "mbox"), "Q2") {
			t.Fatalf("back: %s %q, in its mailbox: %v", q.Status, q.Error, strings.Contains(readF(ctl, "mbox"), "Q2"))
		}
	})
	t.Run("quiet", func(t *testing.T) {
		e := newEnv(t, askCfg)
		st := e.s.st
		e.captureStarts()
		var stops []string
		e.s.stopFn = func(_ Machine, name, ifIdle string) (bool, error) {
			stops = append(stops, name+" "+ifIdle)
			return false, nil
		}
		st.SetDir("lab", "/lab/site", "site")
		const item, sid = "dk-touch003", "sid-touch003"
		st.UpsertItem(store.Item{ID: item, Kind: "issue", Source: "cli", Title: item, Project: "site", Machine: "lab"})
		mustAsk(t, e, item, "Q1", "")
		e.s.helpTick(e.ctx)
		h := onlyHelper(t, e, item)
		e.reportIn(t, h, sid)
		st.PatchSession(sid, store.SessionPatch{State: store.Str("idle")})
		st.MachineError("lab", "down")
		for range 30 {
			e.s.helpTick(e.ctx)
			ageAll(e, 3600)
		}
		st.MachineSeen("lab")
		e.s.helpTick(e.ctx)
		ds, _ := st.ItemDeliveries(item)
		if q := qByText(t, e, item, "Q1"); len(ds) != 0 || len(stops) != 0 || q.Status != store.AskFailed || !strings.Contains(q.Error, "after a day") {
			t.Fatalf("just back: reminders %v, stops %v, %s %q (only the day's limit goes on)", ds, stops, q.Status, q.Error)
		}
		// It's been a day since anything happened, but docket would only
		// now hear of it.
		ageAll(e, 29*60)
		e.s.helpTick(e.ctx)
		if len(stops) != 0 {
			t.Fatalf("29 minutes after it was back: %v", stops)
		}
		ageAll(e, 2*60)
		e.s.helpTick(e.ctx)
		if len(stops) != 1 || stops[0] != h.Run+" "+sid {
			t.Fatalf("31 minutes after it was back: %v", stops)
		}
	})
	t.Run("docket-wasnt-running", func(t *testing.T) {
		e := newEnv(t, askCfg)
		e.s.noteReach()
		ageAll(e, 3600)
		box := e.m
		if w := e.s.waited(box, 0); w < 59*time.Minute {
			t.Fatalf("in touch for an hour: %v", w)
		}
		lab, _ := e.s.cfg.Machine("lab")
		if w := e.s.waited(lab, 0); w < 59*time.Minute {
			t.Fatalf("in touch with lab for an hour: %v", w)
		}
		e.s.st.MachineError("lab", "down") // just now: docket hasn't looked since
		if w := e.s.waited(lab, 0); w != 0 {
			t.Fatalf("lab just went out of touch: %v", w)
		}
		e.s.forgetReach() // as it starts
		if w := e.s.waited(box, 0); w != 0 {
			t.Fatalf("before it has looked: %v", w)
		}
		e.s.noteReach()
		if w := e.s.waited(box, 0); w > time.Minute {
			t.Fatalf("it wasn't running, and that counts: %v", w)
		}
	})
}

// A question docket has said failed isn't handed out again by itself,
// whichever way it failed.
func TestAFailedQuestionIsntHandedOut(t *testing.T) {
	live, _ := fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	st.SetDir("box", t.TempDir(), "site")
	const item, sid = "dk-nomore01", "sid-nomore01"
	h := siteHelper(t, e, item, sid)
	os.Remove(filepath.Join(live, h.Run))
	cwd := filepath.Join(t.TempDir(), "wt")
	st.PatchSession(sid, store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Add(-time.Hour).Unix()), Cwd: store.Str(cwd)})
	mustAsk(t, e, item, "Restart the job", h.ID)
	e.s.followTick(e.ctx)
	for range 5 {
		e.s.deliverAll(e.ctx) // its folder is missing
	}
	e.s.helpTick(e.ctx)
	if q := qByText(t, e, item, "Restart the job"); q.Status != store.AskFailed {
		t.Fatalf("setup: %+v", q)
	}
	mustAsk(t, e, item, "Restart the job!", askNew)
	e.s.helpTick(e.ctx)
	os.MkdirAll(cwd, 0o755) // the folder comes back
	e.s.deliverAll(e.ctx)
	if l := liveSessions(live); len(l) != 1 || strings.HasPrefix(l[0], h.ID) {
		t.Fatalf("two agents have it: %v", l)
	}

	// The week's limit, and a helper that fails, whether or not its message
	// has been sent.
	for name, fail := range map[string]func(){
		"week":   func() { st.SweepQuestions(86400, 0) },
		"helper": func() { st.FailHelper(onlyHelper(t, e, "dk-nomore02"), "x") },
		"sent": func() {
			st.DB.Exec(`UPDATE deliveries SET status='sent', sent_at=1 WHERE item_id='dk-nomore02'`)
			st.SweepQuestions(86400, 0)
		},
	} {
		const item = "dk-nomore02"
		st.DB.Exec(`DELETE FROM helpers WHERE item_id=?`, item)
		st.DB.Exec(`DELETE FROM talk WHERE item_id=?`, item)
		st.DB.Exec(`DELETE FROM deliveries WHERE item_id=?`, item)
		h := siteHelper(t, e, item, "sid-nomore02"+name)
		mustAsk(t, e, item, "Q2", h.ID)
		e.s.followTick(e.ctx)
		st.DB.Exec(`UPDATE talk SET asked_at=asked_at-5 WHERE item_id=?`, item)
		fail()
		q := qByText(t, e, item, "Q2")
		if d, ok := st.GetDelivery(q.DeliveryID); q.Status != store.AskFailed || !ok || d.Status != "dropped" {
			t.Errorf("%s: %s, and its message is %q", name, q.Status, d.Status)
		}
	}
}

// An old run is stopped like any other. docket gives up only after 90 days
// of trying to stop it.
func TestAnOldRunIsStillStopped(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	stops, err := 0, errors.New("not now")
	e.s.stopFn = func(Machine, string, string) (bool, error) { stops++; return false, err }
	st.SetDir("box", t.TempDir(), "site")
	h := siteHelper(t, e, "dk-oldrun01", "sid-oldrun01")
	ageAll(e, 200*86400)
	st.StopRun(h.Run, false)
	e.s.helpTick(e.ctx)
	if r, _ := st.GetRun(h.Run); stops != 1 || r.State != store.RunStop {
		t.Fatalf("%d tries, and it's %s", stops, r.State)
	}
	ageAll(e, 89*86400)
	e.s.helpTick(e.ctx)
	if r, _ := st.GetRun(h.Run); stops != 2 || r.State != store.RunStop {
		t.Fatalf("89 days of trying: %d tries, and it's %s", stops, r.State)
	}
	// Replacing it later doesn't start that over.
	st.LeaveRun(onlyHelper(t, e, "dk-oldrun01"))
	ageAll(e, 2*86400)
	e.s.helpTick(e.ctx)
	if r, _ := st.GetRun(h.Run); stops != 2 || r.State != store.RunStopped {
		t.Fatalf("91 days of trying: %d tries, and it's %s", stops, r.State)
	}
}

// What's on its way to a session still gets there after its id changes
// (/clear gives it a new one). What can't get there any more says so.
func TestAnAnswerFollowsItsSession(t *testing.T) {
	t.Run("build", func(t *testing.T) {
		fakeBins(t)
		e, _, idea, _ := buildingEmailWork(t)
		st := e.s.st
		env := map[string]string{"DOCKET_IDEA": idea, "DOCKET_RUN": idea + "-1"}
		e.sendFrom(t, "box", record.Record{Event: "SessionEnd", SessionID: "sid-build777", Env: env})
		e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: "sid-cleared7", Cwd: "/w", Env: env})
		e.file(t, "sid-cleared7", record.Item{ID: "dk-follows1", Kind: "ask", Title: "Which region?", Project: "site", Options: []string{"us", "eu"}})
		if err := e.s.Decide("dk-follows1", Action{Kind: "choose", Option: 1}); err != nil {
			t.Fatal(err)
		}
		e.s.deliverAll(e.ctx)
		if ds, _ := st.ItemDeliveries("dk-follows1"); len(ds) != 1 || ds[0].Status != "sent" {
			t.Fatalf("the human's answer: %+v", ds)
		}
		sess, _, _ := st.GetSession("sid-cleared7")
		if name, id := e.s.resumeName(sess); name != idea+"-1" || id != idea {
			t.Errorf("it would be resumed as %s (%s), which nothing stops", name, id)
		}
	})
	t.Run("helper", func(t *testing.T) {
		fakeBins(t)
		e := newEnv(t, askCfg)
		st := e.s.st
		st.SetDir("box", t.TempDir(), "site")
		const item = "dk-follows2"
		h := siteHelper(t, e, item, "sid-follows2")
		as := map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run}
		answer := func(id, sid string) (store.Delivery, string, bool) {
			e.sendFrom(t, "box", record.Record{Event: "cli.file", SessionID: sid, Env: as, Item: &record.Item{ID: id, Kind: "ask", Title: id, Project: "site", Options: []string{"done", "skip"}}})
			st.PatchSession(sid, store.SessionPatch{State: store.Str("idle"), HasPlugin: store.Bool(true)})
			if err := e.s.Decide(id, Action{Kind: "choose", Option: 0}); err != nil {
				t.Fatal(err)
			}
			e.s.deliverAll(e.ctx)
			ds, _ := st.ItemDeliveries(id)
			note, stuck := itemView{Ranked: Ranked{Item: mustItem(t, e, id)}, Delivery: ds[0]}.DeliveryNote()
			return ds[0], note, stuck
		}
		e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: "sid-follows3", Env: as})
		if d, note, _ := answer("dk-followsa", "sid-follows3"); d.Status != "sent" {
			t.Fatalf("to the same run under a new id: %s, %q", d.Status, note)
		}
		st.LeaveRun(onlyHelper(t, e, item))
		for _, sid := range []string{"sid-follows2", "sid-follows3"} {
			if d, note, stuck := answer("dk-followsb"+sid[10:], sid); d.Status != "dropped" || !stuck || !strings.Contains(note, "It won't reach the agent: docket has moved on") {
				t.Errorf("%s: docket has moved on, its answer is %s, and the page says %q (stuck: %v)", sid, d.Status, note, stuck)
			}
		}
	})
}

// A stop isn't believed while a resume could still bring its session up:
// one under way, or one that may have worked after docket lost touch.
func TestAStopWaitsOutAResume(t *testing.T) {
	t.Run("under-way", func(t *testing.T) {
		live, ctl := fakeBins(t)
		e := newEnv(t, askCfg)
		st := e.s.st
		dir := t.TempDir()
		st.SetDir("box", dir, "site")
		const item, sid = "dk-waitout1", "sid-waitout1"
		h := siteHelper(t, e, item, sid)
		os.Remove(filepath.Join(live, h.Run))
		st.PatchSession(sid, store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Add(-time.Hour).Unix()), Cwd: store.Str(dir)})
		mustAsk(t, e, item, "Q2", h.ID)
		e.s.followTick(e.ctx)
		touch(ctl, "slow", "") // the sign-in check takes a second
		done := make(chan struct{})
		go func() { e.s.deliverAll(e.ctx); close(done) }()
		time.Sleep(300 * time.Millisecond)
		st.FailQuestion(qByText(t, e, item, "Q2").ID, "the agent hasn't read it")
		tryAgain(t, e, item, "Q2")
		e.s.helpTick(e.ctx)
		if r, _ := st.GetRun(h.Run); r.State != store.RunStop || onlyHelper(t, e, item).Run != "" {
			t.Errorf("while it's being resumed, its run is %q and the helper's is %q", r.State, onlyHelper(t, e, item).Run)
		}
		<-done
		if l := liveSessions(live); len(l) != 1 || l[0] != h.Run {
			t.Fatalf("setup: the resume didn't go through: %v", l)
		}
		ageAll(e, 61)
		e.s.helpTick(e.ctx)
		if l, now := liveSessions(live), onlyHelper(t, e, item); len(l) != 1 || l[0] == h.Run || l[0] != now.Run {
			t.Fatalf("live %v, and the helper's run is %q", l, now.Run)
		}
	})
	t.Run("lost-touch", func(t *testing.T) {
		e := newEnv(t, askCfg)
		st := e.s.st
		e.captureStarts()
		stops := 0
		e.s.stopFn = func(Machine, string, string) (bool, error) { stops++; return false, nil }
		st.SetDir("box", t.TempDir(), "site")
		h := siteHelper(t, e, "dk-waitout2", "sid-waitout2")
		if !st.RaiseRun(h.Run) { // and nothing more is heard of it
			t.Fatal("it's its helper's run")
		}
		st.StopRun(h.Run, false)
		for range 4 {
			e.s.helpTick(e.ctx)
			ageAll(e, 65)
		}
		if r, _ := st.GetRun(h.Run); stops != 4 || r.State != store.RunStop {
			t.Fatalf("within 5 minutes: %d tries, and it's %s", stops, r.State)
		}
		ageAll(e, 65)
		e.s.helpTick(e.ctx)
		if r, _ := st.GetRun(h.Run); r.State != store.RunStopped {
			t.Fatalf("after 5 minutes, it's %s", r.State)
		}
	})
}

// Only a helper's own run is resumed, and not one that's to be stopped
// whatever it's doing. One that was stopped, or is to be if it's idle, is up
// again, so it's stopped again later.
func TestOnlyACurrentRunIsRaised(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", t.TempDir(), "site")
	h := siteHelper(t, e, "dk-raise001", "sid-raise001")
	state := func() string { r, _ := st.GetRun(h.Run); return r.State }
	stopped := func() { r, _ := st.GetRun(h.Run); st.StopTried(r, store.StopDone) }
	for _, from := range []func(){
		func() {},
		func() { st.StopRun(h.Run, true) },
		func() { st.StopRun(h.Run, true); st.RaiseOver(h.Run); stopped() },
	} {
		from()
		was := state()
		if !st.RaiseRun(h.Run) || state() != store.RunUp {
			t.Errorf("%s: not raised, now %s", was, state())
		}
		st.RaiseOver(h.Run)
	}
	st.StopRun(h.Run, false)
	if st.RaiseRun(h.Run) || state() != store.RunStop {
		t.Errorf("to be stopped whatever it's doing, and it was raised (%s)", state())
	}
	stopped()
	st.LeaveRun(onlyHelper(t, e, "dk-raise001"))
	if st.RaiseRun(h.Run) || state() != store.RunStopped {
		t.Errorf("its helper moved on, and it was raised (%s)", state())
	}
	if st.RaiseRun("my-own-session") {
		t.Error("raised what isn't a run")
	}
}

// Stopping one can take a while. By the time the next one's turn comes, it
// may be wanted again. A machine that's out of reach isn't tried.
func TestEachStopIsStillWanted(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", t.TempDir(), "site")
	a, b := siteHelper(t, e, "dk-wanted01", "sid-wanted01"), siteHelper(t, e, "dk-wanted02", "sid-wanted02")
	var stops []string
	e.s.stopFn = func(_ Machine, name, _ string) (bool, error) {
		stops = append(stops, name)
		if name == a.Run {
			mustAsk(t, e, "dk-wanted02", "Q2", b.ID)
			e.s.followTick(e.ctx)
		}
		return false, nil
	}
	st.StopRun(a.Run, true)
	st.StopRun(b.Run, true)
	e.s.stopRuns(e.ctx)
	if r, _ := st.GetRun(b.Run); len(stops) != 1 || r.State != store.RunUp {
		t.Fatalf("stopped %v, and the one that's wanted again is %s", stops, r.State)
	}

	st.SetDir("lab", "/lab/site2", "site2")
	st.UpsertItem(store.Item{ID: "dk-wanted03", Kind: "issue", Source: "cli", Title: "x", Project: "site2", Machine: "lab"})
	mustAsk(t, e, "dk-wanted03", "Q1", "")
	e.s.helpTick(e.ctx)
	c := onlyHelper(t, e, "dk-wanted03")
	st.StopRun(c.Run, false)
	st.MachineError("lab", "down")
	stops = nil
	e.s.stopRuns(e.ctx)
	if len(stops) != 0 {
		t.Fatalf("tried a machine that's down: %v", stops)
	}
	st.MachineSeen("lab")
	e.s.stopRuns(e.ctx)
	if len(stops) != 1 || stops[0] != c.Run {
		t.Fatalf("it's back: %v", stops)
	}
}

// A session docket has the wrong idea of (one stuck as it was resumed, which
// counts as busy, or one whose id changed, which counts as ended) isn't kept
// for good: after a day its machine is asked to stop it, if it's idle.
func TestASessionDocketMisreadsIsStopped(t *testing.T) {
	for _, state := range []string{"busy", "ended", "idle"} {
		t.Run(state, func(t *testing.T) {
			e := newEnv(t, askCfg)
			st := e.s.st
			e.captureStarts()
			var stops []string
			e.s.stopFn = func(_ Machine, name, ifIdle string) (bool, error) {
				stops = append(stops, name+" "+ifIdle)
				return false, nil
			}
			st.SetDir("box", t.TempDir(), "site")
			h := siteHelper(t, e, "dk-misread1", "sid-misread1")
			st.PatchSession("sid-misread1", store.SessionPatch{State: &state, EndedAt: store.Int(time.Now().Unix())})
			ageAll(e, 20*60)
			e.s.helpTick(e.ctx)
			ageAll(e, 3*3600)
			e.s.helpTick(e.ctx)
			if early := len(stops) > 0; early != (state == "idle") {
				t.Fatalf("after 3 hours: %v", stops)
			}
			ageAll(e, 22*3600)
			e.s.helpTick(e.ctx)
			if len(stops) != 1 || stops[0] != h.Run+" sid-misread1" {
				t.Fatalf("after a day: %v", stops)
			}
		})
	}
}

// A question that failed unread isn't its old session's once its helper has
// moved on: its receipt doesn't bring it back. (Its answer still counts.)
func TestALateReceiptDoesntBringBackAnOldQuestion(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", t.TempDir(), "site")
	const item, sid = "dk-latercpt", "sid-latercpt"
	h := siteHelper(t, e, item, sid)
	mustAsk(t, e, item, "Q2", h.ID)
	e.s.followTick(e.ctx)
	q := qByText(t, e, item, "Q2")
	d, _ := st.GetDelivery(q.DeliveryID)
	st.FailQuestion(q.ID, "the agent hasn't read it")
	st.LeaveRun(onlyHelper(t, e, item))
	st.ConfirmDeliveryBy(d.Nonce, sid)
	if q = qByText(t, e, item, "Q2"); q.Status != store.AskFailed {
		t.Fatalf("its old session's receipt brought it back: %+v", q)
	}
	e.says(t, "box", sid, item, "A2", nil)
	if q = qByText(t, e, item, "Q2"); q.Status != store.AskAnswered {
		t.Fatalf("its answer didn't count: %+v", q)
	}
}

// Once a laptop has stopped a session, docket knows it's over, so a
// follow-up doesn't wait in its mailbox.
func TestAStoppedLaptopSessionIsOver(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	h := macHelper(t, e, "dk-macover1", "sid-macover1")
	st.StopRun(h.Run, true)
	e.s.helpTick(e.ctx)
	if got := syncStops(t, e); len(got) != 1 || got[0] != h.Run {
		t.Fatalf("setup: stopped %v", got)
	}
	if sess, _, _ := st.GetSession("sid-macover1"); sess.State != "ended" || sess.EndedAt == 0 {
		t.Fatalf("it's stopped, and docket thinks it's %q", sess.State)
	}
}

// When docket can't read what it handed a laptop, that isn't "nothing".
func TestAReadErrorIsntNothing(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	st.SetDir("mac", "/Users/c/app", "app")
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: "dk-readerr1", Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, "dk-readerr1", "Q1", "")
	e.s.helpTick(e.ctx)
	if r := syncMac(t, e, nil); len(r.Starts) != 1 {
		t.Fatalf("setup: %+v", r)
	}
	before := onlyHelper(t, e, "dk-readerr1")
	st.DB.Exec(`ALTER TABLE starts RENAME TO starts_away`)
	e.s.watchHelpers(e.ctx)
	st.DB.Exec(`ALTER TABLE starts_away RENAME TO starts`)
	if h := onlyHelper(t, e, "dk-readerr1"); h.Run != before.Run || h.Status != store.HelpStarting {
		t.Fatalf("the laptop has its start, and docket took it back: %+v", h)
	}
}

// Whatever a machine's shell prints first, what went wrong is kept: it comes
// last.
func TestWhatWentWrongIsKept(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	e := newEnv(t, askCfg)
	lab, _ := e.s.cfg.Machine("lab")
	noise := strings.Repeat("bash: warning: über-loud startup file. ", 20)
	os.WriteFile(filepath.Join(dir, "ssh"), []byte(fmt.Sprintf("#!/bin/sh\ncat > /dev/null\necho %q >&2\necho %q >&2\nexit 1\n", noise, "docket: "+sessions.SignedOut)), 0o755)
	_, err := e.s.remote(e.ctx, lab, nil, "session", "start")
	if err == nil || !sessions.IsSignedOut(err.Error()) || len(err.Error()) > 320 || strings.ContainsRune(err.Error(), '�') || !strings.HasPrefix(err.Error(), "…") {
		t.Fatalf("%v", err)
	}
}

// Questions from before conversations existed. One an agent has had for a
// day is over, and so is one nobody has got in a week, and neither is news.
// One that's still waiting for its machine goes on waiting.
func TestOldQuestionsAreUpgraded(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	const item = "dk-upgrade1"
	st.UpsertItem(store.Item{ID: item, Kind: "review", Status: "done", Title: "x", Source: "cli", SessionID: "s-upgrade1", Machine: "mac", Project: "site"})
	day := int64(86400)
	for _, c := range []struct {
		id, status string
		age        int64
	}{
		{"had-today", "confirmed", day / 2}, {"had-long-ago", "confirmed", 2 * day},
		{"waiting-30-hours", "pending", 30 * 3600}, {"sent-3-days", "sent", 3 * day}, {"waiting-8-days", "pending", 8 * day},
	} {
		st.AddDelivery(store.Delivery{ID: "d-" + c.id, ItemID: item, Machine: "mac", SessionID: "s-upgrade1", Nonce: "n-" + c.id, Text: "t", Kind: "ask", Question: c.id})
		st.DB.Exec(`UPDATE deliveries SET status=?, created_at=created_at-?, sent_at=?, confirmed_at=CASE WHEN ?='confirmed' THEN ? ELSE NULL END WHERE id=?`,
			c.status, c.age, time.Now().Unix()-c.age, c.status, time.Now().Unix()-c.age, "d-"+c.id)
	}
	st.DB.Exec(`DELETE FROM kv WHERE k='upgrade:talk'`)
	again, err := store.Open(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	again.Close()
	st.SweepQuestions(day, 7*day) // and docket's first look at them
	for text, want := range map[string]string{
		"had-today": "sent confirmed new", "had-long-ago": "failed confirmed seen",
		"waiting-30-hours": "sent pending new", "sent-3-days": "sent sent new", "waiting-8-days": "failed dropped seen",
	} {
		q := qByText(t, e, item, text)
		d, _ := st.GetDelivery(q.DeliveryID)
		seen := "new"
		if q.SeenAt > 0 {
			seen = "seen"
		}
		if got := q.Status + " " + d.Status + " " + seen; got != want {
			t.Errorf("%s: %s, want %s", text, got, want)
		}
	}
	if st := st.TalkStates()[item]; st.Failed {
		t.Error("an old question that's over is shown as news")
	}
}

// A new agent that has answered everything it was asked isn't nudged on
// after a usage limit stops it, nor filed as stuck: there's nothing for it to
// carry on with. One that still has a question is.
func TestUsageLimitLeavesAnAgentThatAnsweredEverything(t *testing.T) {
	for _, open := range []bool{false, true} {
		for _, nudges := range []int64{0, maxLimitNudges} {
			t.Run(fmt.Sprintf("open=%v,nudges=%d", open, nudges), func(t *testing.T) {
				e := newEnv(t, askCfg)
				st := e.s.st
				e.captureStarts()
				st.SetDir("box", t.TempDir(), "site")
				st.UpsertItem(store.Item{ID: "dk-limhelp1", Kind: "issue", Source: "cli", Title: "x", Project: "site"})
				mustAsk(t, e, "dk-limhelp1", "Q1", askNew)
				e.s.helpTick(e.ctx)
				h := onlyHelper(t, e, "dk-limhelp1")
				e.reportIn(t, h, "sid-limhelp1")
				e.got(t, "dk-limhelp1", "sid-limhelp1")
				if !open {
					e.says(t, "box", "sid-limhelp1", "dk-limhelp1", "The answer.", map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run})
				}
				now := time.Now()
				st.PatchSession("sid-limhelp1", store.SessionPatch{State: store.Str("waiting"), WaitingFor: store.Str("error: rate_limit"), HasPlugin: store.Bool(true),
					LimitHitAt: store.Int(now.Add(-3 * time.Hour).Unix()), LimitResetsAt: store.Int(now.Add(-time.Hour).Unix()), LimitNudges: store.Int(nudges)})
				e.s.watchLimits(now)
				nudged := len(limitDeliveries(t, st, "sid-limhelp1")) > 0
				_, stuck := st.ActiveByKey("limit:sid-limhelp1")
				if open != (nudged || stuck) || nudged && stuck {
					t.Fatalf("nudged %v, filed as stuck %v", nudged, stuck)
				}
			})
		}
	}
}

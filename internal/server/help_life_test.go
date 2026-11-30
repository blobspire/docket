package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/store"
)

// The life of a helper: crashes between steps, races, sessions that end,
// hang or come back late, machines that go away. Most of these began as an
// independent reviewer's proofs of bugs in the first version. fakeBins
// stands in for tmux, claude and ssh, so starts and stops really happen, to
// files.

// fakeBins puts a stateful fake tmux (one file per live session), claude and
// ssh first on PATH. Returns the dir holding live sessions.
func fakeBins(t *testing.T) (live string, ctl string) {
	t.Helper()
	bin, live, ctl := t.TempDir(), t.TempDir(), t.TempDir()
	w := func(n, s string) { os.WriteFile(filepath.Join(bin, n), []byte("#!/bin/sh\n"+s), 0o755) }
	w("tmux", `cmd="$1"; shift
name=""; prev=""
for a in "$@"; do case "$prev" in -t|-s) name="${a#=}";; esac; prev="$a"; done
echo "$cmd $name" >> "`+ctl+`/tmux.log"
case "$cmd" in
has-session) test -f "`+live+`/$name";;
new-session) test -f "`+ctl+`/tmux-fail" && exit 1; touch "`+live+`/$name";;
kill-session) rm -f "`+live+`/$name";;
esac`)
	w("claude", `test -f "`+ctl+`/slow" && sleep 1
echo '{"loggedIn":true,"loginExpiresAt":null}'`)
	w("ssh", `if test -f "`+ctl+`/down"; then echo "ssh: connect to host lab-host port 22: Operation timed out" >&2; exit 255; fi
cmd="$(for a in "$@"; do :; done; echo "$a")"
cat > /dev/null
echo "$cmd" >> "`+ctl+`/ssh.log"
name="$(echo "$cmd" | sed -n "s/.*'--name' '\([^']*\)'.*/\1/p")"
case "$cmd" in
*"'session' 'start'"*) touch "`+live+`/$name";;
*"'session' 'stop'"*) rm -f "`+live+`/$name";;
esac`)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
	return live, ctl
}

func liveSessions(dir string) []string {
	var out []string
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func qByText(t *testing.T, e *env, item, text string) store.Talk {
	t.Helper()
	talk, _ := e.s.st.TalkOn(item)
	for _, m := range talk {
		if m.Who == "you" && m.Text == text {
			return m
		}
	}
	t.Fatalf("no question %q on %s: %+v", text, item, talk)
	return store.Talk{}
}

func stageOf(e *env, q store.Talk) string {
	ds, _ := e.s.st.ItemDeliveries(q.ItemID)
	var d store.Delivery
	for _, x := range ds {
		if x.ID == q.DeliveryID {
			d = x
		}
	}
	h, _, _ := e.s.st.GetHelper(q.Via)
	return e.s.askStage(q, d, h)
}

func ageAll(e *env, sec int) {
	for _, q := range []string{
		`UPDATE talk SET sent_at=sent_at-? WHERE sent_at>0`, `UPDATE talk SET got_at=got_at-? WHERE got_at>0`, `UPDATE talk SET created_at=created_at-?`, `UPDATE talk SET asked_at=asked_at-?`, `UPDATE talk SET answered_at=answered_at-? WHERE answered_at>0`,
		`UPDATE deliveries SET tried_at=tried_at-? WHERE tried_at>0`,
		`UPDATE deliveries SET created_at=created_at-?`, `UPDATE deliveries SET sent_at=sent_at-? WHERE sent_at>0`,
		`UPDATE deliveries SET confirmed_at=confirmed_at-? WHERE confirmed_at>0`,
		`UPDATE helpers SET started_at=started_at-? WHERE started_at>0`, `UPDATE helpers SET reset_at=reset_at-?`, `UPDATE helper_runs SET created_at=created_at-?`, `UPDATE helper_runs SET tried_at=tried_at-? WHERE tried_at>0`,
		`UPDATE helper_runs SET raised_at=raised_at-?`, `UPDATE helper_runs SET stop_at=stop_at-? WHERE stop_at>0`, `UPDATE kv SET v=CAST(v AS INTEGER)-? WHERE k LIKE 'reach:%' AND v<>''`, `UPDATE helpers SET updated_at=updated_at-?`,
		`UPDATE sessions SET last_event_at=last_event_at-? WHERE last_event_at>0`, `UPDATE sessions SET ended_at=ended_at-? WHERE ended_at>0`,
		`UPDATE starts SET created_at=created_at-?`, `UPDATE starts SET sent_at=sent_at-? WHERE sent_at>0`,
	} {
		if _, err := e.s.st.DB.Exec(q, sec); err != nil {
			e.t.Fatal(q, err)
		}
	}
}

// tryAgain presses Try again on a failed question.
func tryAgain(t *testing.T, e *env, item, text string) {
	t.Helper()
	q := qByText(t, e, item, text)
	if err := e.s.Decide(item, Action{Kind: "ask-retry", To: q.ID}); err != nil {
		t.Fatalf("Try again on %q (%s, %q): %v", text, q.Status, q.Error, err)
	}
}

// syncStops is the laptop doing what it's told to, and saying so. It returns
// the runs it stopped.
func syncStops(t *testing.T, e *env) (stopped []string) {
	t.Helper()
	for range 3 { // a stop waits until the laptop has said how that run's start went
		wake(e, "mac")
		var rs []record.Record
		for _, st := range syncMac(t, e, nil).Starts {
			event := "session.started"
			if st.Op == "stop" {
				event = "session.stopped"
				stopped = append(stopped, st.Name)
			}
			p, _ := json.Marshal(map[string]any{"start_id": st.ID, "ok": true})
			rs = append(rs, record.Record{Event: event, Payload: p})
		}
		syncMac(t, e, rs)
	}
	return stopped
}

// siteHelper asks Q1 on a fresh item and gets a helper running and answered.
func siteHelper(t *testing.T, e *env, item, sid string) store.Helper {
	t.Helper()
	st := e.s.st
	st.UpsertItem(store.Item{ID: item, Kind: "issue", Source: "cli", Title: item, Project: "site"})
	mustAsk(t, e, item, "Q1", "")
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, item)
	e.reportIn(t, h, sid)
	e.says(t, h.Machine, sid, item, "A1", nil)
	if q := qByText(t, e, item, "Q1"); q.Status != store.AskAnswered {
		t.Fatalf("setup: %+v", q)
	}
	return onlyHelper(t, e, item)
}

// A follow-up whose session can't be resumed fails: no other session gets
// it by itself. Try again starts one, whose answer settles it.
func TestTryAgainAfterARefusedResume(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st, got := e.s.st, e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	h := siteHelper(t, e, "dk-p1000001", "sid-p1000001")
	st.PatchSession("sid-p1000001", store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Add(-time.Hour).Unix()), Cwd: store.Str("/no/such/folder")})
	mustAsk(t, e, "dk-p1000001", "Q2", h.ID)
	e.s.helpTick(e.ctx)
	for i := 0; i < 4; i++ {
		e.s.deliverAll(e.ctx)
	}
	e.s.helpTick(e.ctx)
	e.s.helpTick(e.ctx)
	if q := qByText(t, e, "dk-p1000001", "Q2"); q.Status != store.AskFailed || !strings.Contains(q.Error, "doesn't exist") || len(*got) != 1 {
		t.Fatalf("refused: Q2 %s (%q), %d starts", q.Status, q.Error, len(*got))
	}
	tryAgain(t, e, "dk-p1000001", "Q2")
	e.s.helpTick(e.ctx)
	if len(*got) != 2 || !strings.Contains((*got)[1].prompt, "Q2") {
		t.Fatalf("tried again: %d starts", len(*got))
	}
	h = onlyHelper(t, e, "dk-p1000001")
	e.reportIn(t, h, "sid-p1000002")
	e.says(t, "box", "sid-p1000002", "dk-p1000001", "A2", nil)
	if q := qByText(t, e, "dk-p1000001", "Q2"); q.Status != store.AskAnswered {
		t.Fatalf("the new session answered: %+v", q)
	}
}

// The same when the new session dies without answering.
func TestARetriedFollowUpFailsWhenItsSessionEnds(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg+"[ask]\nmax_running = 1\n")
	st, got := e.s.st, e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	h := siteHelper(t, e, "dk-p1b00001", "sid-p1b00001")
	st.PatchSession("sid-p1b00001", store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Add(-time.Hour).Unix()), Cwd: store.Str("/no/such/folder")})
	mustAsk(t, e, "dk-p1b00001", "Q2", h.ID)
	e.s.helpTick(e.ctx)
	for i := 0; i < 4; i++ {
		e.s.deliverAll(e.ctx)
	}
	e.s.helpTick(e.ctx)
	tryAgain(t, e, "dk-p1b00001", "Q2")
	e.s.helpTick(e.ctx)
	h = onlyHelper(t, e, "dk-p1b00001")
	e.reportIn(t, h, "sid-p1b00002")
	st.PatchSession("sid-p1b00002", store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Add(-time.Hour).Unix())})
	e.s.helpTick(e.ctx)
	st.UpsertItem(store.Item{ID: "dk-p1b00009", Kind: "issue", Source: "cli", Title: "other", Project: "site"})
	mustAsk(t, e, "dk-p1b00009", "Other", "")
	n := len(*got)
	e.s.helpTick(e.ctx)
	if q := qByText(t, e, "dk-p1b00001", "Q2"); q.Status != store.AskFailed || !strings.Contains(q.Error, "ended before") || len(*got) == n {
		t.Fatalf("its session ended without answering: Q2 %q (%q); another item's question started: %v", q.Status, q.Error, len(*got) > n)
	}
}

// Try again on an old failed question while the same agent works on a
// newer one.
func TestTryAgainLeavesAWorkingSessionAlone(t *testing.T) {
	live, _ := fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	dir := t.TempDir()
	st.SetDir("box", dir, "site")
	st.UpsertItem(store.Item{ID: "dk-p2000001", Kind: "issue", Source: "cli", Title: "x", Project: "site"})
	mustAsk(t, e, "dk-p2000001", "Q1", "")
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-p2000001")
	e.reportIn(t, h, "sid-p2000001")
	st.FailQuestion(qByText(t, e, "dk-p2000001", "Q1").ID, "the agent stopped without adding an answer")
	mustAsk(t, e, "dk-p2000001", "Q2 please fix it", h.ID)
	e.s.helpTick(e.ctx)
	e.got(t, "dk-p2000001", "sid-p2000001")
	st.PatchSession("sid-p2000001", store.SessionPatch{State: store.Str("busy")})
	t.Logf("before: live=%v stage(Q2)=%q", liveSessions(live), stageOf(e, qByText(t, e, "dk-p2000001", "Q2 please fix it")))
	if err := e.s.Decide("dk-p2000001", Action{Kind: "ask-retry", To: qByText(t, e, "dk-p2000001", "Q1").ID}); err != nil {
		t.Fatal(err)
	}
	e.s.helpTick(e.ctx)
	if l := liveSessions(live); len(l) != 1 || l[0] != h.Run || onlyHelper(t, e, "dk-p2000001").Run != h.Run {
		t.Fatalf("Try again on Q1 disturbed the session working on Q2 (%s): live %v", h.Run, l)
	}
	e.got(t, "dk-p2000001", "sid-p2000001")
	e.says(t, "box", "sid-p2000001", "dk-p2000001", "Both done", nil)
	q1, q2 := qByText(t, e, "dk-p2000001", "Q1"), qByText(t, e, "dk-p2000001", "Q2 please fix it")
	if q1.Status != store.AskAnswered || q2.Status != store.AskAnswered {
		t.Fatalf("after it answered: Q1=%s Q2=%s stage(Q2)=%q", q1.Status, q2.Status, stageOf(e, q2))
	}
}

// A follow-up resumes the ended session, which never comes up.
func TestAFollowUpNobodyReadsDoesntHang(t *testing.T) {
	liveDir, _ := fakeBins(t)
	e := newEnv(t, askCfg+"[ask]\nmax_running = 1\n")
	st, got := e.s.st, e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	h := siteHelper(t, e, "dk-p3000001", "sid-p3000001")
	dir := t.TempDir()
	st.PatchSession("sid-p3000001", store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Add(-time.Hour).Unix()), Cwd: store.Str(dir)})
	mustAsk(t, e, "dk-p3000001", "Q2", h.ID)
	e.s.helpTick(e.ctx)
	for i := 0; i < 8; i++ {
		e.s.deliverAll(e.ctx)
		// claude exits at once (its transcript is gone, say): tmux closes.
		for _, n := range liveSessions(liveDir) {
			os.Remove(filepath.Join(liveDir, n))
		}
		ageAll(e, 600)
		e.s.applySessions("box", []byte("[]"))
		e.s.helpTick(e.ctx)
	}
	ds, _ := st.ItemDeliveries("dk-p3000001")
	t.Logf("delivery: status=%s method=%s attempts=%d", ds[0].Status, ds[0].Method, ds[0].Attempts)
	st.UpsertItem(store.Item{ID: "dk-p3000009", Kind: "issue", Source: "cli", Title: "other", Project: "site"})
	mustAsk(t, e, "dk-p3000009", "Other", "")
	n := len(*got)
	for i := 0; i < 5; i++ {
		ageAll(e, 86400)
		e.s.deliverAll(e.ctx)
		e.s.helpTick(e.ctx)
	}
	q := qByText(t, e, "dk-p3000001", "Q2")
	other := qByText(t, e, "dk-p3000009", "Other")
	if q.Status == store.AskSent {
		t.Fatalf("5 days on: Q2 %q (%q), no Try again; the other item's question is %q (%q), started: %v", q.Status, stageOf(e, q), other.Status, stageOf(e, other), len(*got) > n)
	}
}

// Docket stops after withdrawing a sleeping laptop's start, before
// requeueing the helper.
func TestACrashAfterWithdrawingAStartRecovers(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("mac", "/Users/c/app", "app")
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: "dk-p4000001", Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, "dk-p4000001", "Q1", "")
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-p4000001")
	starts, _ := st.StartsForIdea(h.ID)
	if h.Status != store.HelpStarting || len(starts) != 1 || !st.ExpireStart(starts[0].ID) {
		t.Fatalf("setup %+v %+v", h, starts)
	}
	// (crash here) ... and docket is back.
	for i := 0; i < 5; i++ {
		ageAll(e, 86400)
		wake(e, "mac")
		e.s.helpTick(e.ctx)
	}
	h = onlyHelper(t, e, "dk-p4000001")
	q := qByText(t, e, "dk-p4000001", "Q1")
	starts, _ = st.StartsForIdea(h.ID)
	if h.Status == store.HelpStarting && len(starts) == 1 {
		t.Fatalf("5 days on, laptop awake: helper %s, question %s (%q), starts %d", h.Status, q.Status, stageOf(e, q), len(starts))
	}
}

// Docket stops between failing a helper and failing its questions.
func TestAFailedHelperLeavesNoQuestionHanging(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	st.UpsertItem(store.Item{ID: "dk-p5000001", Kind: "issue", Source: "cli", Title: "x", Project: "site"})
	mustAsk(t, e, "dk-p5000001", "Q1", "")
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-p5000001")
	st.DB.Exec(`UPDATE helpers SET status='failed', error='never reported in' WHERE id=?`, h.ID) // an older docket's half-done write
	for i := 0; i < 5; i++ {
		ageAll(e, 86400)
		e.s.helpTick(e.ctx)
	}
	q := qByText(t, e, "dk-p5000001", "Q1")
	if q.Status == store.AskSent {
		t.Fatalf("5 days on: question %s (%q), no Try again", q.Status, stageOf(e, q))
	}
}

// Docket stops between storing a question for the filing agent and
// queueing its delivery.
func TestAnUndeliverableQuestionDoesntHang(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	st.PatchSession("s-p6own001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
	e.file(t, "s-p6own001", record.Item{ID: "dk-p6000001", Kind: "ask", Title: "x", Project: "site"})
	mustAsk(t, e, "dk-p6000001", "Q1", "")
	st.DB.Exec(`DELETE FROM deliveries`) // (they're one write now: this is a damaged database)
	again, err := store.Open(st.Path())  // restart
	if err != nil {
		t.Fatal(err)
	}
	again.Close()
	for i := 0; i < 8; i++ {
		ageAll(e, 86400)
		e.s.deliverAll(e.ctx)
		e.s.helpTick(e.ctx)
	}
	q := qByText(t, e, "dk-p6000001", "Q1")
	ds, _ := st.ItemDeliveries("dk-p6000001")
	body := getOK(t, e, "/item/dk-p6000001")
	if q.Status == store.AskSent && len(ds) == 0 {
		t.Fatalf("5 days on: question %s (%q), deliveries %d, Try again offered: %v", q.Status, stageOf(e, q), len(ds), strings.Contains(body, "data-ask-retry"))
	}
}

// Try again stops the old session; its SessionEnd hook arrives while the
// helper waits for a place.
func TestAStoppedSessionCantTakeItsHelperBack(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg+"[ask]\nmax_running = 1\n")
	st, got := e.s.st, e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	st.UpsertItem(store.Item{ID: "dk-p7000001", Kind: "issue", Source: "cli", Title: "x", Project: "site"})
	mustAsk(t, e, "dk-p7000001", "Q1", "")
	e.s.helpTick(e.ctx)
	old := onlyHelper(t, e, "dk-p7000001")
	e.reportIn(t, old, "sid-p7000001")
	st.PatchSession("sid-p7000001", store.SessionPatch{State: store.Str("ended"), Cwd: store.Str("")}) // and can't be resumed
	st.FailQuestion(qByText(t, e, "dk-p7000001", "Q1").ID, "the agent's session ended before it answered")
	// Another question takes the only place.
	st.UpsertItem(store.Item{ID: "dk-p7000002", Kind: "issue", Source: "cli", Title: "y", Project: "site"})
	mustAsk(t, e, "dk-p7000002", "Other", "")
	e.s.helpTick(e.ctx)
	n := len(*got)
	if err := e.s.Decide("dk-p7000001", Action{Kind: "ask-retry", To: qByText(t, e, "dk-p7000001", "Q1").ID}); err != nil {
		t.Fatal(err)
	}
	e.s.helpTick(e.ctx)
	// The session docket just stopped says goodbye.
	e.sendFrom(t, "box", record.Record{Event: "SessionEnd", SessionID: "sid-p7000001", Cwd: "/w", Env: map[string]string{"DOCKET_HELP": old.ID, "DOCKET_RUN": old.Run}})
	h := onlyHelper(t, e, "dk-p7000001")
	e.s.helpTick(e.ctx)
	ds, _ := st.ItemDeliveries("dk-p7000001")
	if h.Status != store.HelpQueued {
		sess, _, _ := st.GetSession(h.SessionID)
		t.Fatalf("the stopped run took the helper back: status=%s session=%s (%s); new starts=%d; deliveries to the old session=%d (over max_running=1)", h.Status, h.SessionID, sess.State, len(*got)-n, len(ds))
	}
}

// While docket finds a place (git pull in its clone), the session Try
// again stopped says goodbye.
func TestAStoppedSessionCantDisturbPlacement(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	st.UpsertItem(store.Item{ID: "dk-p8000001", Kind: "issue", Source: "cli", Title: "x", Project: "site"})
	mustAsk(t, e, "dk-p8000001", "Q1", "")
	e.s.helpTick(e.ctx)
	old := onlyHelper(t, e, "dk-p8000001")
	e.reportIn(t, old, "sid-p8000001")
	// From now on the project is only a clone, and git takes a second.
	remote := t.TempDir()
	st.DB.Exec(`DELETE FROM project_dirs`)
	st.SetDir("mac", "/Users/c/site", "site")
	st.SetDirRemote("mac", "/Users/c/site", remote)
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nsleep 1\nfor a in \"$@\"; do :; done\ncase \"$1\" in clone) mkdir -p \"$a\";; esac\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	st.PatchSession("sid-p8000001", store.SessionPatch{State: store.Str("ended"), Cwd: store.Str("")})
	st.FailQuestion(qByText(t, e, "dk-p8000001", "Q1").ID, "the agent's session ended before it answered")
	if err := e.s.Decide("dk-p8000001", Action{Kind: "ask-retry", To: qByText(t, e, "dk-p8000001", "Q1").ID}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { e.s.helpTick(e.ctx); close(done) }()
	time.Sleep(300 * time.Millisecond)
	e.sendFrom(t, "box", record.Record{Event: "SessionEnd", SessionID: "sid-p8000001", Cwd: "/w", Env: map[string]string{"DOCKET_HELP": old.ID, "DOCKET_RUN": old.Run}})
	<-done
	h := onlyHelper(t, e, "dk-p8000001")
	q := qByText(t, e, "dk-p8000001", "Q1")
	if h.Status != store.HelpStarting {
		t.Fatalf("helper %s (%q); question %s (%q)", h.Status, h.Error, q.Status, q.Error)
	}
}

// Two failed questions, each with a Try again. Both are pressed, the
// second while the first one's session is being started.
func TestTwoTryAgainsStartOneSession(t *testing.T) {
	live, ctl := fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	dir := t.TempDir()
	st.SetDir("box", dir, "site")
	st.UpsertItem(store.Item{ID: "dk-p9000001", Kind: "issue", Source: "cli", Title: "x", Project: "site"})
	os.WriteFile(filepath.Join(ctl, "tmux-fail"), nil, 0o644)
	mustAsk(t, e, "dk-p9000001", "Q1", "")
	mustAsk(t, e, "dk-p9000001", "Q2", "")
	e.s.helpTick(e.ctx)
	q1, q2 := qByText(t, e, "dk-p9000001", "Q1"), qByText(t, e, "dk-p9000001", "Q2")
	if q1.Status != store.AskFailed || q2.Status != store.AskFailed {
		t.Fatalf("setup: %+v %+v", q1, q2)
	}
	if b := getOK(t, e, "/item/dk-p9000001"); strings.Count(b, "data-ask-retry=") != 2 {
		t.Fatalf("setup: want two Try again buttons, have %d", strings.Count(b, "data-ask-retry="))
	}
	os.Remove(filepath.Join(ctl, "tmux-fail"))
	os.WriteFile(filepath.Join(ctl, "slow"), nil, 0o644) // `claude auth status` takes a second
	if err := e.s.Decide("dk-p9000001", Action{Kind: "ask-retry", To: q1.ID}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { e.s.helpTick(e.ctx); close(done) }()
	time.Sleep(400 * time.Millisecond)
	if err := e.s.Decide("dk-p9000001", Action{Kind: "ask-retry", To: q2.ID}); err != nil {
		t.Fatal(err)
	}
	<-done
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-p9000001")
	log, _ := os.ReadFile(filepath.Join(ctl, "tmux.log"))
	if l := liveSessions(live); len(l) != 1 {
		// Does anything ever stop the first one?
		e.reportIn(t, h, "sid-p9000001")
		e.says(t, "box", "sid-p9000001", "dk-p9000001", "A", nil)
		for i := 0; i < 5; i++ {
			ageAll(e, 86400)
			e.s.helpTick(e.ctx)
		}
		t.Fatalf("live sessions for one item: %v (docket thinks it's %s); 5 days on, live: %v\n%s", l, h.Run, liveSessions(live), log)
	}
}

// A pull machine drops off the network for a few seconds when a
// follow-up is sent.
func TestABlipLeavesOneSession(t *testing.T) {
	live, ctl := fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	st.SetDir("lab", "/lab/site", "site")
	st.SetDir("box", t.TempDir(), "site") // somewhere else to go
	st.UpsertItem(store.Item{ID: "dk-p1000010", Kind: "issue", Source: "cli", Title: "x", Project: "site", Machine: "lab"})
	mustAsk(t, e, "dk-p1000010", "Q1", "")
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-p1000010")
	e.reportIn(t, h, "sid-p1000010")
	e.says(t, "lab", "sid-p1000010", "dk-p1000010", "A1", nil)
	st.PatchSession("sid-p1000010", store.SessionPatch{State: store.Str("idle")})
	t.Logf("before: helper %s, live %v", h.Run, liveSessions(live))
	os.WriteFile(filepath.Join(ctl, "down"), nil, 0o644)
	mustAsk(t, e, "dk-p1000010", "Q2", h.ID)
	e.s.helpTick(e.ctx)
	start := time.Now()
	for i := 0; i < 4; i++ {
		e.s.deliverAll(e.ctx) // runs every 5 s, and whenever ingest handles anything
	}
	t.Logf("4 delivery attempts used up in %v", time.Since(start).Round(time.Millisecond))
	e.s.helpTick(e.ctx)
	os.Remove(filepath.Join(ctl, "down"))
	h = onlyHelper(t, e, "dk-p1000010")
	q := qByText(t, e, "dk-p1000010", "Q2")
	t.Logf("after the blip: helper %s run=%s; Q2 %s (%q); live %v", h.Status, h.Run, q.Status, q.Error, liveSessions(live))
	// Back in time: the same session gets it.
	e.s.deliverAll(e.ctx)
	if l := liveSessions(live); len(l) != 1 || l[0] != h.Run || q.Status != store.AskSent {
		t.Fatalf("after a short outage: %v live, helper's run %q, Q2 %s", l, h.Run, q.Status)
	}
	run := h.Run

	// Not back in time: the question fails, and nobody gets it, its own
	// agent included, until the human tries again.
	e.got(t, "dk-p1000010", "sid-p1000010")
	e.says(t, "lab", "sid-p1000010", "dk-p1000010", "A2", nil)
	os.WriteFile(filepath.Join(ctl, "down"), nil, 0o644)
	mustAsk(t, e, "dk-p1000010", "Q3", h.ID)
	e.s.helpTick(e.ctx)
	for i := 0; i < 5; i++ {
		e.s.deliverAll(e.ctx)
		ageAll(e, 600)
		e.s.helpTick(e.ctx)
	}
	h, q = onlyHelper(t, e, "dk-p1000010"), qByText(t, e, "dk-p1000010", "Q3")
	if l := liveSessions(live); q.Status != store.AskFailed || h.Run != run || len(l) != 1 || l[0] != run {
		t.Fatalf("a long outage: Q3 %s (%q), helper's run %q, live %v", q.Status, q.Error, h.Run, l)
	}
	os.Remove(filepath.Join(ctl, "down"))
	tries := func() (n int) {
		st.DB.QueryRow(`SELECT COUNT(*) FROM deliveries WHERE talk_id=? AND status IN ('pending','sent')`, q.ID).Scan(&n)
		return n
	}
	e.s.deliverAll(e.ctx)
	if q = qByText(t, e, "dk-p1000010", "Q3"); q.Status != store.AskFailed || tries() != 0 {
		t.Fatalf("it failed, and it's still on its way (%d): %+v", tries(), q)
	}
	// If it had got there by then, a receipt still brings it back.
	var nonce string
	st.DB.QueryRow(`SELECT nonce FROM deliveries WHERE id=?`, q.DeliveryID).Scan(&nonce)
	st.ConfirmDeliveryBy(nonce, "sid-p1000010")
	if q = qByText(t, e, "dk-p1000010", "Q3"); q.Status != store.AskSent || q.Error != "" {
		t.Fatalf("it got there after all: %+v", q)
	}
	e.says(t, "lab", "sid-p1000010", "dk-p1000010", "A3", nil)
	if q, l := qByText(t, e, "dk-p1000010", "Q3"), liveSessions(live); q.Status != store.AskAnswered || len(l) != 1 {
		t.Fatalf("after its answer: %+v, live %v", q, l)
	}
}

// The item came from a pull machine that's down. docs/ask.md: "on the
// machine the item came from when that's up, else wherever an idea would run".
func TestADownMachineIsSkipped(t *testing.T) {
	_, ctl := fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	st.SetDir("lab", "/lab/site", "site")
	st.SetDir("box", t.TempDir(), "site")
	st.UpsertItem(store.Item{ID: "dk-p10b0001", Kind: "issue", Source: "cli", Title: "x", Project: "site", Machine: "lab"})
	os.WriteFile(filepath.Join(ctl, "down"), nil, 0o644)
	st.MachineError("lab", "ssh: connect to host lab-host port 22: Operation timed out")
	mustAsk(t, e, "dk-p10b0001", "Q1", "")
	for i := 0; i < 3; i++ {
		e.s.helpTick(e.ctx)
		q := qByText(t, e, "dk-p10b0001", "Q1")
		h := onlyHelper(t, e, "dk-p10b0001")
		t.Logf("try %d: helper %s on %s; question %s (%q)", i+1, h.Status, h.Machine, q.Status, q.Error)
		if q.Status != store.AskFailed {
			return
		}
		e.s.Decide("dk-p10b0001", Action{Kind: "ask-retry", To: q.ID})
	}
	t.Fatal("never tried box, which has the project's folder")
}

// The alert that says lab is unreachable, with docket's code on lab.
func TestAnUnreachableAlertIsLookedIntoFromTheServer(t *testing.T) {
	_, ctl := fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	st.SetDir("lab", "/lab/docket", "docket")
	st.SetDir("box", t.TempDir(), "docket")
	os.WriteFile(filepath.Join(ctl, "down"), nil, 0o644)
	alert(e, "dk-p10c0001", "machine:lab", "lab")
	mustAsk(t, e, "dk-p10c0001", "Is it back?", "")
	for i := 0; i < 3; i++ {
		e.s.helpTick(e.ctx)
		q := qByText(t, e, "dk-p10c0001", "Is it back?")
		h := onlyHelper(t, e, "dk-p10c0001")
		t.Logf("try %d: helper %s on %s; question %s (%q)", i+1, h.Status, h.Machine, q.Status, q.Error)
		if q.Status != store.AskFailed {
			return
		}
		e.s.Decide("dk-p10c0001", Action{Kind: "ask-retry", To: q.ID})
	}
	t.Fatal("the agent asked about an unreachable machine only ever starts on that machine")
}

// The laptop's agent reads a follow-up and ends its turn without
// answering; the laptop sleeps before its next sync, so the receipt and the
// Stop arrive together, later.
func TestLateEventsDontHideAnIdleAgent(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg+"[ask]\nmax_running = 1\n")
	st, got := e.s.st, e.captureStarts()
	st.SetDir("mac", "/Users/c/app", "app")
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: "dk-p1100001", Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, "dk-p1100001", "Q1", "")
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-p1100001")
	e.reportIn(t, h, "sid-p1100001")
	e.says(t, "mac", "sid-p1100001", "dk-p1100001", "A1", nil)
	mustAsk(t, e, "dk-p1100001", "Q2", h.ID)
	e.s.helpTick(e.ctx)
	r := syncMac(t, e, nil)
	if len(r.Deliveries) != 1 {
		t.Fatalf("setup: %+v", r)
	}
	d := r.Deliveries[0]
	// An hour passes; the laptop wakes and syncs what happened back then.
	ageAll(e, 3600)
	env := map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run}
	at := func(ago time.Duration) string { return time.Now().Add(-ago).UTC().Format(time.RFC3339Nano) }
	rc, _ := json.Marshal(map[string]string{"nonce": d.Nonce})
	syncMac(t, e, []record.Record{
		{Event: "docket.receipt", SessionID: "sid-p1100001", TS: at(59 * time.Minute), Payload: rc},
		{Event: "Stop", SessionID: "sid-p1100001", TS: at(58 * time.Minute), Env: env},
		{Event: "Notification", SessionID: "sid-p1100001", TS: at(57 * time.Minute), Env: env, Payload: json.RawMessage(`{"notification_type":"idle_prompt"}`)},
	})
	n := 0
	for i := 0; i < 20; i++ {
		ageAll(e, 600)
		wake(e, "mac")
		e.s.helpTick(e.ctx)
	}
	ds, _ := st.ItemDeliveries("dk-p1100001")
	for _, x := range ds {
		if x.Kind == "note" {
			n++
		}
	}
	q := qByText(t, e, "dk-p1100001", "Q2")
	sess, _, _ := st.GetSession("sid-p1100001")
	st.UpsertItem(store.Item{ID: "dk-p1100009", Kind: "issue", Source: "cli", Title: "other", Project: "app"})
	mustAsk(t, e, "dk-p1100009", "Other", "")
	k := len(*got)
	e.s.helpTick(e.ctx)
	starts, _ := st.Starts("", "pending")
	if n == 0 && q.Status == store.AskSent {
		t.Fatalf("idle %v: reminders %d, Q2 %s (%q); confirmed %v after its last event; a question on another item is started: %v", time.Since(time.Unix(sess.LastEventAt, 0)).Round(time.Minute), n, q.Status, stageOf(e, q), time.Duration(ds[0].ConfirmedAt-sess.LastEventAt)*time.Second, len(*got) > k || len(starts) > 0)
	}
}

// syncMac is the laptop's sync, carrying records.
func syncMac(t *testing.T, e *env, rs []record.Record) SyncReply {
	t.Helper()
	var b strings.Builder
	for _, r := range rs {
		recSeq++
		r.V, r.ID, r.Machine = 1, fmt.Sprintf("01REVIEW%018d", recSeq), "mac"
		if r.TS == "" {
			r.TS = time.Now().UTC().Format(time.RFC3339Nano)
		}
		j, _ := json.Marshal(r)
		b.Write(j)
		b.WriteByte('\n')
	}
	b.WriteString(`{"_cursor":"c` + fmt.Sprint(recSeq) + `","_more":false}` + "\n")
	reply, err := e.s.Receive("mac", strings.NewReader(b.String()), nil, Hashes{Rules: "-", Context: "-"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.Process(e.s.st, 50); err != nil {
		t.Fatal(err)
	}
	return reply
}

// Another agent adds news to the item while its own agent has a
// question. The question is its own agent's to answer.
func TestAnotherAgentsNewsIsntTheAnswer(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	st.PatchSession("s-p12a0001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
	st.PatchSession("s-p12b0001", store.SessionPatch{Machine: store.Str("lab"), State: store.Str("busy"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
	e.file(t, "s-p12a0001", record.Item{ID: "dk-p1200001", Kind: "review", Title: "Result", Project: "site"})
	e.s.Decide("dk-p1200001", Action{Kind: "done"})
	mustAsk(t, e, "dk-p1200001", "Which seed?", "")
	e.got(t, "dk-p1200001", "s-p12a0001")
	e.says(t, "lab", "s-p12b0001", "dk-p1200001", "FYI: I pushed the plots.", nil) // never asked
	q := qByText(t, e, "dk-p1200001", "Which seed?")
	a := lastTalk(t, e, "dk-p1200001")
	e.says(t, "box", "s-p12a0001", "dk-p1200001", "Seed 1004.", nil)
	talk, _ := st.TalkOn("dk-p1200001")
	it := mustItem(t, e, "dk-p1200001")
	var inTalk bool
	for _, m := range talk {
		inTalk = inTalk || m.Text == "Seed 1004."
	}
	last := talk[len(talk)-1]
	st.SeeTalk("dk-p1200001", last.ID)
	if q.Status == store.AskAnswered || !inTalk {
		t.Fatalf("after another agent's news: question %s, shown as answered by session %s on %s: %q\nthe real answer is in the conversation: %v, in the item's text: %v; the closed item is listed under New answers: %v",
			q.Status, a.SessionID, a.Machine, a.Text, inTalk, strings.Contains(it.Body, "Seed 1004."), strings.Contains(getOK(t, e, "/"), `aria-label="New answers"`))
	}
}

// An item re-filed each night by a new session. Each is asked
// something; the first one's answer must not settle the second's question.
func TestEachFilerAnswersItsOwnQuestion(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	for _, s := range []string{"s-mon00001", "s-tue00001"} {
		st.PatchSession(s, store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
	}
	e.file(t, "s-mon00001", record.Item{ID: "dk-p12b0001", Kind: "review", Title: "Nightly", Project: "site", Key: "nightly"})
	mustAsk(t, e, "dk-p12b0001", "Why was Monday slow?", "")
	e.file(t, "s-tue00001", record.Item{ID: "dk-p12b0002", Kind: "review", Title: "Nightly", Project: "site", Key: "nightly"})
	mustAsk(t, e, "dk-p12b0001", "And Tuesday?", "")
	e.got(t, "dk-p12b0001", "")
	q1, q2 := qByText(t, e, "dk-p12b0001", "Why was Monday slow?"), qByText(t, e, "dk-p12b0001", "And Tuesday?")
	if q1.SessionID != "s-mon00001" || q2.SessionID != "s-tue00001" {
		t.Fatalf("setup: %+v %+v", q1, q2)
	}
	e.says(t, "box", "s-mon00001", "dk-p12b0001", "Monday: a slow disk.", nil)
	q2 = qByText(t, e, "dk-p12b0001", "And Tuesday?")
	e.says(t, "box", "s-tue00001", "dk-p12b0002", "Tuesday: the GPU.", nil)
	talk, _ := st.TalkOn("dk-p12b0001")
	if q2.Status == store.AskAnswered {
		t.Fatalf("Monday's agent settled Tuesday's question; Tuesday's answer in the conversation: %v, in the item's text: %v", talk[len(talk)-1].Text == "Tuesday: the GPU.", strings.Contains(mustItem(t, e, "dk-p12b0001").Body, "Tuesday: the GPU."))
	}
}

// Docket stops after applying an answer and before marking its event
// processed, so the event is applied again.
func TestAReplayedAnswerChangesNothing(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	st.PatchSession("s-p13a0001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
	e.file(t, "s-p13a0001", record.Item{ID: "dk-p1300001", Kind: "review", Title: "Result", Project: "site", Body: "The report."})
	mustAsk(t, e, "dk-p1300001", "Which seed?", "")
	e.got(t, "dk-p1300001", "s-p13a0001")
	e.says(t, "box", "s-p13a0001", "dk-p1300001", "Seed 1004.", nil)
	st.DB.Exec(`UPDATE events SET processed=0 WHERE event='cli.add'`)
	var un int
	st.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE processed=0`).Scan(&un)
	if _, err := ingest.Process(st, 50); err != nil {
		t.Fatal(err)
	}
	it := mustItem(t, e, "dk-p1300001")
	talk, _ := st.TalkOn("dk-p1300001")
	if un != 1 || it.Body != "The report." {
		t.Fatalf("replayed %d event(s): talk has %d messages, and the item's text is now %q", un, len(talk), it.Body)
	}
}

// An answer an earlier session of the helper sent, about an earlier
// question, arrives after the human asked something new.
func TestAnOldRunCantAnswerWhatItNeverHad(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("mac", "/Users/c/app", "app")
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: "dk-p1400001", Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, "dk-p1400001", "Q1", "")
	e.s.helpTick(e.ctx)
	old := onlyHelper(t, e, "dk-p1400001")
	e.reportIn(t, old, "sid-p1400001")
	st.PatchSession("sid-p1400001", store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Add(-time.Hour).Unix())})
	e.s.helpTick(e.ctx) // "ended before it answered"
	mustAsk(t, e, "dk-p1400001", "Q2 restart the server", old.ID)
	wake(e, "mac")
	e.s.helpTick(e.ctx)
	syncStops(t, e) // a new one starts once the old one is known to be stopped
	ageAll(e, 61)
	wake(e, "mac")
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-p1400001")
	if h.Run == old.Run || qByText(t, e, "dk-p1400001", "Q2 restart the server").Status != store.AskSent {
		t.Fatalf("setup: %+v", h)
	}
	e.says(t, "mac", "sid-p1400001", "dk-p1400001", "Answer to Q1.", map[string]string{"DOCKET_HELP": old.ID, "DOCKET_RUN": old.Run})
	q := qByText(t, e, "dk-p1400001", "Q2 restart the server")
	if q.Status == store.AskAnswered {
		t.Fatalf("the earlier run never had Q2, but Q2 is %s (helper %s, run %s)", q.Status, h.Status, h.Run)
	}
}

// A sleeping laptop's idle agent is told to stop; the human follows up
// before the laptop wakes.
func TestAFollowUpCallsOffAPlannedStop(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("mac", "/Users/c/app", "app")
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: "dk-p1500001", Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, "dk-p1500001", "Q1", "")
	e.s.helpTick(e.ctx)
	syncMac(t, e, nil) // takes the start
	h := onlyHelper(t, e, "dk-p1500001")
	e.reportIn(t, h, "sid-p1500001")
	e.says(t, "mac", "sid-p1500001", "dk-p1500001", "A1", nil)
	st.PatchSession("sid-p1500001", store.SessionPatch{State: store.Str("idle")})
	st.DB.Exec(`UPDATE machines SET last_seen_at=last_seen_at-3600`) // asleep
	ageAll(e, 3600)
	e.s.helpTick(e.ctx)
	mustAsk(t, e, "dk-p1500001", "Q2", h.ID)
	e.s.helpTick(e.ctx)
	r := syncMac(t, e, nil) // it wakes
	var stops []string
	for _, x := range r.Starts {
		if x.Op == "stop" {
			stops = append(stops, x.Name)
		}
	}
	if len(r.Deliveries) == 1 && len(stops) == 1 {
		t.Fatalf("one sync brings the follow-up for %s and the order to stop its session %v (the laptop puts the message in the mailbox, then stops it)", r.Deliveries[0].SessionID, stops)
	}
}

// The same words to a different agent, within a minute.
func TestTheSameWordsCanGoToAnotherAgent(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	st.PatchSession("s-p17a0001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
	e.file(t, "s-p17a0001", record.Item{ID: "dk-p1700001", Kind: "review", Title: "Result", Project: "site"})
	mustAsk(t, e, "dk-p1700001", "Why?", store.ViaOwn)
	mustAsk(t, e, "dk-p1700001", "Why?", askNew)
	if hs, _ := st.HelpersOn("dk-p1700001"); len(hs) == 0 {
		t.Fatal("asking a new agent the same thing said ok, and did nothing")
	}
}

// Docket stops after asking a dictated question, before recording that
// it did.
func TestADictatedQuestionIsAskedOnce(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	e.s.cfg.Chief.Claude = "/nonexistent"
	st.SetDir("box", "/srv/site", "site")
	st.UpsertItem(store.Item{ID: "dk-p1800001", Kind: "issue", Source: "cli", Title: "x", Project: "site"})
	st.AddDictation(store.Dictation{ID: "dict-p1800001", Source: "voice", Status: store.DictSent, Text: "restart it", AskItem: "dk-p1800001", AskTo: askNew})
	e.s.ideasTick(e.ctx)
	st.DB.Exec(`UPDATE dictations SET status='routing', updated_at=updated_at-700`) // the last write is lost; docket is back in 12 minutes
	ageAll(e, 700)
	e.s.ideasTick(e.ctx)
	hs, _ := st.HelpersOn("dk-p1800001")
	talk, _ := st.TalkOn("dk-p1800001")
	if len(hs) != 1 {
		t.Fatalf("one dictation, asked %d times, of %d agents", len(talk), len(hs))
	}
}

// Tries count starts since the human last asked.
func TestEachQuestionGetsItsOwnTries(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	h := siteHelper(t, e, "dk-p1900001", "sid-p190000")
	st.DB.Exec(`UPDATE sessions SET kind='interactive'`)
	for i := 1; i <= 5; i++ {
		h = onlyHelper(t, e, "dk-p1900001")
		st.PatchSession(h.SessionID, store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Add(-time.Hour).Unix()), Cwd: store.Str("/no/such")})
		mustAsk(t, e, "dk-p1900001", fmt.Sprintf("Follow-up %d", i), h.ID)
		e.s.helpTick(e.ctx)
		for j := 0; j < 4; j++ {
			e.s.deliverAll(e.ctx)
		}
		e.s.helpTick(e.ctx)
		tryAgain(t, e, "dk-p1900001", fmt.Sprintf("Follow-up %d", i)) // its session can't be resumed
		e.s.helpTick(e.ctx)
		q := qByText(t, e, "dk-p1900001", fmt.Sprintf("Follow-up %d", i))
		h = onlyHelper(t, e, "dk-p1900001")
		if q.Status != store.AskSent || h.Status != store.HelpStarting {
			t.Fatalf("follow-up %d: %s (%q), helper %s (tries=%d)", i, q.Status, q.Error, h.Status, h.Tries)
		}
		e.reportIn(t, h, fmt.Sprintf("sid-p190%03d", i))
		e.says(t, "box", fmt.Sprintf("sid-p190%03d", i), "dk-p1900001", "ok", nil)
		if q := qByText(t, e, "dk-p1900001", fmt.Sprintf("Follow-up %d", i)); q.Status != store.AskAnswered {
			t.Fatalf("follow-up %d isn't settled by its answer: %+v", i, q)
		}
	}
}

// "It can't close docket's own alerts": an agent asked about one item
// closes an alert, and closes another agent's item.
func TestWhatAHelperMayClose(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	h := siteHelper(t, e, "dk-p2000010", "sid-p2000010")
	alert(e, "dk-p20alert", "machine:lab", "lab")
	e.file(t, "s-filer020", record.Item{ID: "dk-p20other", Kind: "ask", Title: "Ship?", Project: "site"})
	env := map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run}
	o := ingest.Options{HelperClosed: e.s.helperClosed}
	e.send(t, record.Record{Event: "cli.done", SessionID: "sid-p2000010", Env: env, Done: &record.Done{ItemID: "dk-p20alert", Note: "fixed"}}, o)
	e.send(t, record.Record{Event: "cli.done", SessionID: "sid-p2000010", Env: env, Done: &record.Done{ItemID: "dk-p20other", Note: "shipped"}}, o)
	a, b := mustItem(t, e, "dk-p20alert"), mustItem(t, e, "dk-p20other")
	ds, _ := st.ItemDeliveries("dk-p20other")
	if a.Status != "open" || (b.Status == "done" && len(ds) == 0) {
		t.Fatalf("docket's alert: %s; another agent's item: %s, and its agent was told %d times", a.Status, b.Status, len(ds))
	}
}

// Reopening an item a helper closed.
func TestReopeningSaysWhoClosedIt(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	st.PatchSession("s-filer021", store.SessionPatch{Machine: store.Str("box"), State: store.Str("busy"), HasPlugin: store.Bool(true)})
	e.file(t, "s-filer021", record.Item{ID: "dk-p2100001", Kind: "issue", Title: "Site is down", Project: "site"})
	mustAsk(t, e, "dk-p2100001", "Restart it", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-p2100001")
	e.reportIn(t, h, "sid-p2100001")
	e.send(t, record.Record{Event: "cli.done", SessionID: "sid-p2100001", Done: &record.Done{ItemID: "dk-p2100001", Note: "Restarted."}}, ingest.Options{HelperClosed: e.s.helperClosed})
	if err := e.s.Decide("dk-p2100001", Action{Kind: "reopen"}); err != nil {
		t.Fatal(err)
	}
	ds, _ := st.ItemDeliveries("dk-p2100001")
	for _, d := range ds {
		if strings.Contains(d.Text, "which you closed") {
			t.Fatalf("to %s: %s", d.SessionID, d.Text)
		}
	}
}

// A late answer to a question that's been queued again.
func TestALateAnswerSettlesAQueuedQuestion(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st, got := e.s.st, e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	st.UpsertItem(store.Item{ID: "dk-p2500001", Kind: "issue", Source: "cli", Title: "x", Project: "site"})
	mustAsk(t, e, "dk-p2500001", "Delete the old logs", "")
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-p2500001")
	e.reportIn(t, h, "sid-p2500001")
	q := qByText(t, e, "dk-p2500001", "Delete the old logs")
	st.FailQuestion(q.ID, "the agent's session ended before it answered")
	e.s.Decide("dk-p2500001", Action{Kind: "ask-retry", To: q.ID})
	e.says(t, "box", "sid-p2500001", "dk-p2500001", "Done: deleted them.", map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run})
	e.s.helpTick(e.ctx)
	q = qByText(t, e, "dk-p2500001", "Delete the old logs")
	if len(*got) > 1 {
		t.Fatalf("the late answer is in the conversation, but the question is %s and a second session was started to do it again", q.Status)
	}
}

// Where P15 ends. consumed: the session took the message before the
// stop landed. Otherwise it was stopped first.
func TestAStopThatWinsTheRace(t *testing.T) {
	for _, consumed := range []bool{true, false} {
		name := map[bool]string{true: "consumed", false: "unread"}[consumed]
		t.Run(name, func(t *testing.T) {
			fakeBins(t)
			e := newEnv(t, askCfg)
			st := e.s.st
			e.captureStarts()
			st.SetDir("mac", "/Users/c/app", "app")
			wake(e, "mac")
			st.UpsertItem(store.Item{ID: "dk-p15b0001", Kind: "issue", Source: "cli", Title: "x", Project: "app"})
			mustAsk(t, e, "dk-p15b0001", "Q1", "")
			e.s.helpTick(e.ctx)
			syncMac(t, e, nil)
			h := onlyHelper(t, e, "dk-p15b0001")
			e.reportIn(t, h, "sid-p15b0001")
			e.says(t, "mac", "sid-p15b0001", "dk-p15b0001", "A1", nil)
			st.PatchSession("sid-p15b0001", store.SessionPatch{State: store.Str("idle")})
			st.DB.Exec(`UPDATE machines SET last_seen_at=last_seen_at-3600`)
			ageAll(e, 3600)
			e.s.helpTick(e.ctx)
			mustAsk(t, e, "dk-p15b0001", "Q2", h.ID)
			e.s.helpTick(e.ctx)
			r := syncMac(t, e, nil)
			env := map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run}
			var rs []record.Record
			if consumed {
				rc, _ := json.Marshal(map[string]string{"nonce": r.Deliveries[0].Nonce})
				rs = append(rs, record.Record{Event: "docket.receipt", SessionID: "sid-p15b0001", Payload: rc})
			}
			rs = append(rs, record.Record{Event: "SessionEnd", SessionID: "sid-p15b0001", Env: env})
			syncMac(t, e, rs)
			ageAll(e, 600)
			wake(e, "mac")
			e.s.helpTick(e.ctx)
			q := qByText(t, e, "dk-p15b0001", "Q2")
			h = onlyHelper(t, e, "dk-p15b0001")
			if consumed { // it had it: no other session may, unless the human says so
				if q.Status != store.AskFailed {
					t.Fatalf("its session ended with it: Q2 %s (%q)", q.Status, stageOf(e, q))
				}
				return
			}
			// Not read, as far as docket knows: it fails, and only the human
			// has another session get it.
			if q.Status != store.AskFailed || !strings.Contains(q.Error, "ended before it read it") {
				t.Fatalf("its session ended first: Q2 %s (%q)", q.Status, q.Error)
			}
			tryAgain(t, e, "dk-p15b0001", "Q2")
			e.s.helpTick(e.ctx)
			syncStops(t, e)
			ageAll(e, 61)
			wake(e, "mac")
			e.s.helpTick(e.ctx)
			if h = onlyHelper(t, e, "dk-p15b0001"); h.Status != store.HelpStarting {
				t.Fatalf("tried again: helper %s (%q)", h.Status, h.Error)
			}
			e.reportIn(t, h, "sid-p15b0002")
			e.says(t, "mac", "sid-p15b0002", "dk-p15b0001", "A2", nil)
			if q = qByText(t, e, "dk-p15b0001", "Q2"); q.Status != store.AskAnswered {
				t.Fatalf("after the new session answers: Q2 %s (%q)", q.Status, stageOf(e, q))
			}
		})
	}
}

// The human moved a question on from a session, whose receipt for it then
// arrives. It stays where it is now, and the old session isn't kept for it.
// Its answer still counts. (And a restart doesn't add the question again.)
func TestALateReceiptDoesntTakeAQuestionBack(t *testing.T) {
	for name, c := range map[string]struct {
		sql, want string
	}{
		"never sent": {``, store.AskWaiting},
		"maybe sent": {`UPDATE deliveries SET status='sent', attempts=1, tried_at=1`, store.AskFailed},
		"a try that failed, as far as docket knows": {`UPDATE deliveries SET attempts=1, tried_at=1`, store.AskFailed},
		"a try under way": {`UPDATE deliveries SET tried_at=1`, store.AskFailed},
	} {
		t.Run(strings.ReplaceAll(name, " ", "-"), func(t *testing.T) {
			fakeBins(t)
			e := newEnv(t, askCfg)
			st := e.s.st
			e.captureStarts()
			var stopped []string
			e.s.stopFn = func(_ Machine, name, ifIdle string) (bool, error) {
				stopped = append(stopped, name+ifIdle)
				return false, nil
			}
			st.SetDir("box", "/srv/site", "site")
			h := siteHelper(t, e, "dk-p2200001", "sid-p2200001")
			mustAsk(t, e, "dk-p2200001", "Q2", h.ID)
			e.s.helpTick(e.ctx)
			ds, _ := st.ItemDeliveries("dk-p2200001")
			if c.sql != "" {
				st.DB.Exec(c.sql)
			}
			if err := st.LeaveRun(onlyHelper(t, e, "dk-p2200001")); err != nil {
				t.Fatal(err)
			}
			if q := qByText(t, e, "dk-p2200001", "Q2"); q.Status != c.want {
				t.Fatalf("moved on: %+v, want %s", q, c.want)
			}
			st.ConfirmDeliveryBy(ds[0].Nonce, "sid-p2200001")
			if q := qByText(t, e, "dk-p2200001", "Q2"); q.Status != c.want || q.HadBy("sid-p2200001") || !q.EverHadBy("sid-p2200001") {
				t.Fatalf("after its receipt: %+v, want %s", q, c.want)
			}
			e.s.helpTick(e.ctx)
			if len(stopped) != 1 || stopped[0] != h.Run {
				t.Fatalf("stopped %v, want %s, whatever it's doing", stopped, h.Run)
			}
			e.says(t, "box", "sid-p2200001", "dk-p2200001", "A2", nil)
			if q := qByText(t, e, "dk-p2200001", "Q2"); q.Status != store.AskAnswered {
				t.Fatalf("the old session's answer: %+v", q)
			}
			again, err := store.Open(st.Path())
			if err != nil {
				t.Fatal(err)
			}
			again.Close()
			talk, _ := st.TalkOn("dk-p2200001")
			n := 0
			for _, m := range talk {
				if m.Text == "Q2" {
					n++
				}
			}
			if n != 1 {
				t.Errorf("Q2 is in the conversation %d times after a restart", n)
			}
		})
	}
}

// Nothing an agent machine can send may stop ingest: no error, no panic, and
// every event ends up processed, in any order, and again when replayed.
func TestMalformedEventsNeverStopIngest(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	h := siteHelper(t, e, "dk-fuzz0001", "sid-fuzz0001")
	mustAsk(t, e, "dk-fuzz0001", "Q2", h.ID)
	e.s.helpTick(e.ctx)
	e.got(t, "dk-fuzz0001", "sid-fuzz0001")
	alert(e, "dk-fuzzalrt", "machine:lab", "lab")
	st.AddStart(store.Start{ID: "start-h", Machine: "mac", Op: "start", Name: "help-zzzzzzzz-1", IdeaID: "help-zzzzzzzz"})
	st.AddStart(store.Start{ID: "start-i", Machine: "mac", Op: "start", Name: "idea-zzzzzzzz-1", IdeaID: "help-"})
	rng := rand.New(rand.NewSource(1))
	pick := func(v ...string) string { return v[rng.Intn(len(v))] }
	bad := []string{"", "\x00", "help-", "help-zzzzzzzz", strings.Repeat("x", 70000), "\xff\xfe", "'; DROP TABLE talk;--", h.ID, "idea-none"}
	var evs []store.RawEvent
	for i := 0; i < 3000; i++ {
		ev := pick("cli.add", "cli.done", "cli.file", "SessionStart", "SessionEnd", "Stop", "UserPromptSubmit", "Notification", "docket.receipt", "session.started", "cli.idea", "StopFailure", "job.beat", "nonsense")
		r := record.Record{V: rng.Intn(2), Event: ev, SessionID: pick(append(bad, "sid-fuzz0001")...), TS: pick("", "yesterday", "9999-12-31T23:59:59Z", "0001-01-01T00:00:00Z", time.Now().UTC().Format(time.RFC3339)),
			Env: map[string]string{"DOCKET_HELP": pick(bad...), "DOCKET_RUN": pick(append(bad, h.Run)...), "DOCKET_IDEA": pick(bad...)}}
		item := pick("dk-fuzz0001", "dk-fuzzalrt", "dk-none", "", "\x00", strings.Repeat("y", 9000))
		pl := map[string]any{"item_id": item, "text": pick("", "answer", strings.Repeat("z", 60000), "\x00\xff"), "start_id": pick("start-h", "start-i", "none", ""), "ok": rng.Intn(2) == 0, "op": pick("done", "take", "x"), "id": pick(bad...), "nonce": pick(bad...), "prompt": "[docket #abcdef12] x"}
		r.Payload, _ = json.Marshal(pl)
		if ev == "cli.done" && rng.Intn(4) > 0 {
			r.Done = &record.Done{ItemID: item, Note: pick("", "note"), Key: pick("", "k")}
		}
		b, _ := json.Marshal(r)
		switch rng.Intn(12) {
		case 0:
			b = []byte(`{"v":1,"event":"` + ev + `","payload":[1,2],"env":{"DOCKET_HELP":"` + h.ID + `"}}`)
		case 1:
			b = b[:len(b)/2]
		case 2:
			b = []byte(`{"v":1,"event":"` + ev + `","env":null,"payload":null,"done":null,"session_id":"sid-fuzz0001"}`)
		}
		evs = append(evs, store.RawEvent{ID: fmt.Sprintf("01FUZZ%06d", i), Event: ev, Body: b})
	}
	if _, err := st.IngestBatch("box", evs, ""); err != nil {
		t.Fatal(err)
	}
	for pass := 1; pass <= 2; pass++ {
		n, err := ingest.ProcessWith(st, 200, ingest.Options{HelperClosed: e.s.helperClosed})
		var left int
		st.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE processed=0`).Scan(&left)
		t.Logf("pass %d: handled %d, err=%v, left=%d; alert=%s; talk rows=%d", pass, n, err, left, mustItem(t, e, "dk-fuzzalrt").Status, func() int { x, _ := st.TalkOn("dk-fuzz0001"); return len(x) }())
		if err != nil || left != 0 {
			t.Fatal("ingest stopped")
		}
		st.DB.Exec(`UPDATE events SET processed=0 WHERE id LIKE '01FUZZ%'`)
	}
	e.s.helpTick(e.ctx)
	getOK(t, e, "/")
	getOK(t, e, "/item/dk-fuzz0001")
}

// Old client on a pull machine: its start is refused. Does docket try the
// next machine, as it does for a laptop?
func TestAnOldClientIsSkipped(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	st.SetDir("lab", "/lab/site", "site")
	st.SetDir("box", t.TempDir(), "site")
	old := &remoteError{msg: `docket: bad idea id "help-abcdefgh"`, refused: true}
	e.s.startFn = failOn("lab", old)
	st.UpsertItem(store.Item{ID: "dk-p3000010", Kind: "issue", Source: "cli", Title: "x", Project: "site", Machine: "lab"})
	mustAsk(t, e, "dk-p3000010", "Q1", "")
	e.s.helpTick(e.ctx)
	q := qByText(t, e, "dk-p3000010", "Q1")
	if h := onlyHelper(t, e, "dk-p3000010"); q.Status != store.AskSent || h.Machine != "box" {
		t.Fatalf("an old docket on lab should send it to box: %s (%q), helper on %q", q.Status, q.Error, h.Machine)
	}
}

// Agents stuck on a permission prompt hold every place; what does the
// next question say?
func TestAgentsWaitingForTheHumanHoldNoPlace(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	for _, id := range []string{"dk-p2600001", "dk-p2600002", "dk-p2600003", "dk-p2600004"} {
		st.UpsertItem(store.Item{ID: id, Kind: "issue", Source: "cli", Title: id, Project: "site"})
		mustAsk(t, e, id, "Q", "")
		e.s.helpTick(e.ctx)
		if h := onlyHelper(t, e, id); h.Status == store.HelpStarting {
			e.reportIn(t, h, "sid-"+id)
			st.PatchSession("sid-"+id, store.SessionPatch{State: store.Str("waiting"), WaitingFor: store.Str("permission: rm")})
		}
	}
	if h := onlyHelper(t, e, "dk-p2600004"); h.Status != store.HelpRunning {
		t.Fatalf("three agents waiting for the human hold up the 4th question: %s (%q)", h.Status, stageOf(e, qByText(t, e, "dk-p2600004", "Q")))
	}
}

// Asking changes nothing that machines are sent, or the ordinary answer path.
func TestAskingLeavesContextAndAnswersAlone(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	st.PatchSession("s-ctx00001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
	e.file(t, "s-ctx00001", record.Item{ID: "dk-ctx00001", Kind: "ask", Title: "Ship?", Project: "site", Options: []string{"yes", "no"}})
	before, _ := e.s.ContextFor("box")
	mustAsk(t, e, "dk-ctx00001", "SECRETQ", "")
	mustAsk(t, e, "dk-ctx00001", "SECRETQ2", askNew)
	after, _ := e.s.ContextFor("box")
	if strings.Contains(string(after), "SECRETQ") || len(before) != len(after) {
		t.Fatalf("context.json changed:\n%s\n%s", before, after)
	}
	if err := e.s.Decide("dk-ctx00001", Action{Kind: "choose", Option: 0}); err != nil {
		t.Fatal(err)
	}
	ds, _ := st.ItemDeliveries("dk-ctx00001")
	var ans store.Delivery
	for _, d := range ds {
		if d.Kind == "ask" { // the question's receipt isn't the answer's
			st.ConfirmDelivery(d.Nonce)
		} else if d.Kind == "answer" {
			ans = d
		}
	}
	if s := mustItem(t, e, "dk-ctx00001").Status; s != "answered" {
		t.Fatalf("a question's receipt moved the item to %s", s)
	}
	st.ConfirmDelivery(ans.Nonce)
	if s := mustItem(t, e, "dk-ctx00001").Status; s != "delivered" {
		t.Fatalf("after the answer's receipt: %s", s)
	}
	// Undo takes back a decision, never a question.
	e.file(t, "s-ctx00001", record.Item{ID: "dk-ctx00002", Kind: "review", Title: "R", Project: "site"})
	mustAsk(t, e, "dk-ctx00002", "Q?", "")
	e.s.Decide("dk-ctx00002", Action{Kind: "done"})
	e.s.Decide("dk-ctx00002", Action{Kind: "undo"})
	ds, _ = st.ItemDeliveries("dk-ctx00002")
	n := 0
	for _, d := range ds {
		if d.Kind == "ask" && d.Status == "pending" {
			n++
		}
	}
	if n != 1 || mustItem(t, e, "dk-ctx00002").Status != "open" {
		t.Fatalf("undo: %d question deliveries, %s", n, mustItem(t, e, "dk-ctx00002").Status)
	}
}

func failOn(name string, err error) func(ctx context.Context, m Machine, prompt string, args []string) error {
	return func(_ context.Context, m Machine, _ string, _ []string) error {
		if m.Name == name {
			return err
		}
		return nil
	}
}

// One helper's slow start (a git clone, or ssh to a slow machine) and a
// follow-up for another helper whose session is up.
func TestASlowStartDoesntHoldUpFollowUps(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	h := siteHelper(t, e, "dk-p3100001", "sid-p3100001")
	st.PatchSession("sid-p3100001", store.SessionPatch{State: store.Str("idle")})
	release := make(chan struct{})
	e.s.startFn = func(context.Context, Machine, string, []string) error { <-release; return nil }
	st.UpsertItem(store.Item{ID: "dk-p3100002", Kind: "issue", Source: "cli", Title: "slow", Project: "site"})
	mustAsk(t, e, "dk-p3100002", "Slow one", "")
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{}, 2)
	for _, l := range []struct {
		kick chan struct{}
		fn   func(context.Context)
	}{{e.s.helpKick, e.s.helpTick}, {e.s.followKick, e.s.followTick}} { // the loops, as Run has them
		go func() {
			defer func() { done <- struct{}{} }()
			for ctx.Err() == nil {
				l.fn(ctx)
				select {
				case <-ctx.Done():
				case <-l.kick:
				}
			}
		}()
	}
	time.Sleep(200 * time.Millisecond)
	mustAsk(t, e, "dk-p3100001", "Quick follow-up", h.ID)
	status := ""
	for i := 0; i < 100 && status != store.AskSent; i++ {
		time.Sleep(20 * time.Millisecond)
		status = qByText(t, e, "dk-p3100001", "Quick follow-up").Status
	}
	close(release)
	cancel()
	kick(e.s.helpKick)
	kick(e.s.followKick)
	<-done
	<-done
	if status != store.AskSent {
		t.Fatalf("another helper's slow start holds up a follow-up: %s", status)
	}
}

// The server is signed out and the laptop asleep: an hour of one-minute
// retries.
func TestSignedOutAndAsleepChecksRarely(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	calls := 0
	e.s.startFn = func(context.Context, Machine, string, []string) error {
		calls++
		return errors.New(sessions.SignedOut)
	}
	st.SetDir("box", "/srv/docket", "docket")
	st.SetDir("mac", "/Users/c/docket", "docket")
	alert(e, "dk-p3200001", "email-account:x", "")
	mustAsk(t, e, "dk-p3200001", "Q", "")
	versions := map[string]bool{}
	for i := 0; i < 60; i++ {
		e.s.helpTick(e.ctx)
		versions[st.Version()] = true
		st.DB.Exec(`UPDATE helpers SET updated_at=updated_at-61`)
	}
	h := onlyHelper(t, e, "dk-p3200001")
	if h.Status != store.HelpAway || h.Tries != 0 || calls > 8 || len(versions) > 30 {
		t.Fatalf("an hour signed out and asleep: status=%s tries=%d, %d sign-in checks, %d page versions", h.Status, h.Tries, calls, len(versions))
	}
}

// Try again pressed twice on the same question.
func TestTryAgainCountsOnce(t *testing.T) {
	fakeBins(t)
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	failed := func(i int) (string, string) {
		id := fmt.Sprintf("dk-p33%05d", i)
		st.UpsertItem(store.Item{ID: id, Kind: "issue", Source: "cli", Title: id, Project: "site"})
		mustAsk(t, e, id, "Q", "")
		h := onlyHelper(t, e, id)
		e.s.failHelper(h, "boom")
		return id, qByText(t, e, id, "Q").ID
	}
	id, q := failed(0)
	e1, e2 := e.s.Decide(id, Action{Kind: "ask-retry", To: q}), e.s.Decide(id, Action{Kind: "ask-retry", To: q})
	if e1 != nil || e2 == nil {
		t.Error("a second press was accepted")
	}
	both := 0
	for i := 1; i <= 100; i++ {
		id, q := failed(i)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		gate := make(chan struct{})
		for k := range errs {
			wg.Add(1)
			go func() { defer wg.Done(); <-gate; errs[k] = e.s.Decide(id, Action{Kind: "ask-retry", To: q}) }()
		}
		close(gate)
		wg.Wait()
		if errs[0] == nil && errs[1] == nil {
			both++
		}
	}
	if both > 0 {
		t.Errorf("two presses at once were both accepted in %d of 100 tries", both)
	}
}

// A machine docket knows it can't reach isn't even tried.
func TestADownMachineIsntTried(t *testing.T) {
	e := newEnv(t, askCfg)
	st, got := e.s.st, e.captureStarts()
	st.SetDir("lab", "/lab/site", "site")
	st.SetDir("box", t.TempDir(), "site")
	st.UpsertItem(store.Item{ID: "dk-down0001", Kind: "issue", Source: "cli", Title: "x", Project: "site", Machine: "lab"})
	st.MachineError("lab", "ssh: connect to host lab-host port 22: Operation timed out")
	mustAsk(t, e, "dk-down0001", "Q1", "")
	e.s.helpTick(e.ctx)
	if len(*got) != 1 || (*got)[0].machine != "box" {
		t.Fatalf("lab is down: %+v", *got)
	}
}

// When docket can't tell whether a session started, it doesn't start
// another: the first could be at work. If it is, it carries on.
func TestAnUnsureStartIsntTriedElsewhere(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	var tried []string
	e.s.startFn = func(_ context.Context, m Machine, _ string, _ []string) error {
		tried = append(tried, m.Name)
		return errors.New("lab: exit status 255: Connection to lab-host closed by remote host.")
	}
	st.SetDir("lab", "/lab/site", "site")
	st.SetDir("box", t.TempDir(), "site")
	st.UpsertItem(store.Item{ID: "dk-unsure01", Kind: "issue", Source: "cli", Title: "x", Project: "site", Machine: "lab"})
	mustAsk(t, e, "dk-unsure01", "Q1", "")
	for i := 0; i < 3; i++ {
		e.s.helpTick(e.ctx)
	}
	h, q := onlyHelper(t, e, "dk-unsure01"), lastTalk(t, e, "dk-unsure01")
	if len(tried) != 1 || tried[0] != "lab" || h.Status != store.HelpFailed || q.Status != store.AskFailed || !strings.Contains(q.Error, "can't tell") {
		t.Fatalf("tried %v: helper %s, question %s (%q)", tried, h.Status, q.Status, q.Error)
	}
	e.reportIn(t, h, "sid-unsure01")
	if q = lastTalk(t, e, "dk-unsure01"); q.Status != store.AskSent || onlyHelper(t, e, "dk-unsure01").Status != store.HelpRunning {
		t.Fatalf("it had started: %+v", q)
	}
	e.says(t, "lab", "sid-unsure01", "dk-unsure01", "Here's why.", nil)
	if q = qByText(t, e, "dk-unsure01", "Q1"); q.Status != store.AskAnswered {
		t.Fatalf("its answer: %+v", q)
	}
}

// docket doesn't start sessions without end for one question.
func TestAHelpersStartsAreLimited(t *testing.T) {
	e := newEnv(t, askCfg)
	st, got := e.s.st, e.captureStarts()
	st.SetDir("box", t.TempDir(), "site")
	st.UpsertItem(store.Item{ID: "dk-limit001", Kind: "issue", Source: "cli", Title: "x", Project: "site"})
	mustAsk(t, e, "dk-limit001", "Q1", "")
	st.DB.Exec(`UPDATE helpers SET tries=?`, helpTries)
	e.s.helpTick(e.ctx)
	h, q := onlyHelper(t, e, "dk-limit001"), lastTalk(t, e, "dk-limit001")
	if len(*got) != 0 || h.Status != store.HelpFailed || q.Status != store.AskFailed {
		t.Fatalf("after %d tries it started %d more: helper %s, question %s", helpTries, len(*got), h.Status, q.Status)
	}
	// Trying again yourself is a fresh start.
	if err := e.s.Decide("dk-limit001", Action{Kind: "ask-retry", To: q.ID}); err != nil {
		t.Fatal(err)
	}
	e.s.helpTick(e.ctx)
	if len(*got) != 1 {
		t.Fatal("Try again didn't start one")
	}
}

// A session docket can't stop yet is tried every minute until it can, and
// then never again.
func TestStopsAreTriedOnceAMinute(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", t.TempDir(), "site")
	h := siteHelper(t, e, "dk-stops001", "sid-stops001")
	tries, fail := 0, true
	e.s.stopFn = func(m Machine, name, ifIdle string) (bool, error) {
		if name != h.Run || m.Name != "box" || ifIdle != "" {
			t.Errorf("stopped %s on %s (only if %q is idle)", name, m.Name, ifIdle)
		}
		tries++
		if fail {
			return false, errors.New("not now")
		}
		return false, nil
	}
	st.StopRun(h.Run, false)
	for i := 0; i < 3; i++ {
		e.s.helpTick(e.ctx)
	}
	if tries != 1 {
		t.Fatalf("%d tries in a minute", tries)
	}
	ageAll(e, 61)
	fail = false
	for i := 0; i < 3; i++ {
		e.s.helpTick(e.ctx)
		ageAll(e, 61)
	}
	if r, _ := st.GetRun(h.Run); tries != 2 || r.State != store.RunStopped {
		t.Fatalf("%d tries, and it's %q", tries, r.State)
	}
}

// The filing agent's late answer settles a question docket gave up on, for
// three days. After that, what it adds is news.
func TestAFilingAgentsLateAnswer(t *testing.T) {
	for _, c := range []struct {
		days    int
		settles bool
	}{{2, true}, {4, false}} {
		e := newEnv(t, askCfg)
		st := e.s.st
		st.PatchSession("s-late0001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
		e.file(t, "s-late0001", record.Item{ID: "dk-late0001", Kind: "review", Title: "Result", Project: "site"})
		mustAsk(t, e, "dk-late0001", "Which seed?", "")
		e.got(t, "dk-late0001", "s-late0001")
		ageAll(e, c.days*24*3600)
		e.s.helpTick(e.ctx)
		if q := qByText(t, e, "dk-late0001", "Which seed?"); q.Status != store.AskFailed {
			t.Fatalf("after %d days: %+v", c.days, q)
		}
		e.says(t, "box", "s-late0001", "dk-late0001", "Seed 1004.", nil)
		q, it := qByText(t, e, "dk-late0001", "Which seed?"), mustItem(t, e, "dk-late0001")
		if (q.Status == store.AskAnswered) != c.settles || strings.Contains(it.Body, "Seed 1004.") == c.settles {
			t.Errorf("after %d days: question %s, item text %q", c.days, q.Status, it.Body)
		}
	}
}

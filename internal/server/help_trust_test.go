package server

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/store"
)

func trustCfg(ntfy string) string {
	return `person = "Cole"
system_project = "admin"
[ntfy]
server = "` + ntfy + `"
topic = "t"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "mac"
mode = "push"
`
}

// startedAgo backdates a helper's start.
func startedAgo(e *env, h store.Helper, d time.Duration) {
	e.s.st.DB.Exec(`UPDATE helpers SET started_at=? WHERE id=?`, time.Now().Add(-d).Unix(), h.ID)
}

// A new agent's first run in a folder Claude hasn't trusted waits on the
// trust question. Within a minute its question fails saying which folder,
// the phone buzzes once, and Try again says yes on that run, which goes on:
// no second run, and the question it was started with is its own.
func TestANewAgentAtTheTrustQuestion(t *testing.T) {
	ntfy, pushes := fakeNtfy(t)
	e := newEnv(t, trustCfg(ntfy.URL))
	st := e.s.st
	got := e.captureStarts()
	screen := map[string]sessions.Peek{}
	peeks := 0
	e.s.peekFn = func(ctx context.Context, m Machine, name string) (sessions.Peek, error) {
		peeks++
		return screen[name], nil
	}
	var trusted []string
	e.s.trustFn = func(ctx context.Context, m Machine, name, dir string) error {
		trusted = append(trusted, m.Name+" "+name+" "+dir)
		return nil
	}
	st.UpsertItem(store.Item{ID: "dk-trust0001", Kind: "issue", Source: "cli", Title: "Odd logs", Project: "newproj"})
	mustAsk(t, e, "dk-trust0001", "What is this?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-trust0001")
	if len(*got) != 1 || h.Status != store.HelpStarting || h.Machine != "box" {
		t.Fatalf("setup: %+v, starts %d", h, len(*got))
	}
	screen[h.Run] = sessions.Peek{State: "trust", Dir: h.Dir}
	e.s.helpTick(e.ctx)
	if peeks != 0 {
		t.Fatalf("looked %d time(s) before %s", peeks, trustCheckAfter)
	}
	startedAgo(e, h, time.Minute)
	mustAsk(t, e, "dk-trust0001", "And where does it come from?", h.ID)
	for range 2 {
		e.s.helpTick(e.ctx)
	}
	f := onlyHelper(t, e, "dk-trust0001")
	q := qByText(t, e, "dk-trust0001", "What is this?")
	q2 := qByText(t, e, "dk-trust0001", "And where does it come from?")
	if f.Status != store.HelpFailed || q.Status != store.AskFailed || q2.Status != store.AskFailed ||
		!strings.Contains(q.Error, h.Dir) || !strings.Contains(q.Error, "Try again") || pushes() != 1 {
		t.Fatalf("at the trust question: %+v; %s %q; %s; %d pushes", f, q.Status, q.Error, q2.Status, pushes())
	}
	if body := get(e, "/item/dk-trust0001"); !strings.Contains(body, `data-ask-retry="`+q.ID+`"`) {
		t.Fatal("no Try again on the question")
	}

	// Try again (on either): docket answers the question on that run, in its folder.
	if err := e.s.Decide("dk-trust0001", Action{Kind: "ask-retry", To: q2.ID}); err != nil {
		t.Fatal(err)
	}
	if len(trusted) != 1 || trusted[0] != "box "+h.Run+" "+h.Dir {
		t.Fatalf("trusted %v", trusted)
	}
	if err := e.s.Decide("dk-trust0001", Action{Kind: "ask-retry", To: q.ID}); err == nil || len(trusted) != 1 {
		t.Fatalf("a second tap: %v, trusted %v", err, trusted)
	}
	// The one asked while it was starting waits for it again; the first is its run's.
	if q, q2 := qByText(t, e, "dk-trust0001", "What is this?"), qByText(t, e, "dk-trust0001", "And where does it come from?"); q.Status != store.AskSent || q.Run != h.Run || q2.Status != store.AskWaiting {
		t.Fatalf("after Try again: %s %s, %s", q.Status, q.Run, q2.Status)
	}
	// The answer didn't take: it fails again, without another push, and
	// Try again answers again.
	startedAgo(e, h, time.Minute)
	e.s.helpTick(e.ctx)
	if f := onlyHelper(t, e, "dk-trust0001"); f.Status != store.HelpFailed || pushes() != 1 {
		t.Fatalf("still asking: %+v, %d pushes", f, pushes())
	}
	if err := e.s.Decide("dk-trust0001", Action{Kind: "ask-retry", To: q.ID}); err != nil || len(trusted) != 2 {
		t.Fatalf("again: %v, trusted %v", err, trusted)
	}
	screen[h.Run] = sessions.Peek{State: "running"}
	for range 2 {
		e.s.helpTick(e.ctx)
	}
	if now := onlyHelper(t, e, "dk-trust0001"); now.Status != store.HelpStarting || now.Run != h.Run || len(*got) != 1 {
		t.Fatalf("after Try again: %+v, starts %d", now, len(*got))
	}
	// Its session reports in, with the question it was started with.
	e.sendFrom(t, "box", record.Record{Event: "SessionStart", SessionID: "sid-trusted1", Cwd: h.Dir, Env: map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run}})
	e.s.helpTick(e.ctx)
	if now := onlyHelper(t, e, "dk-trust0001"); now.Status != store.HelpRunning || now.SessionID != "sid-trusted1" {
		t.Fatalf("after report-in: %+v", now)
	}
	if q := qByText(t, e, "dk-trust0001", "What is this?"); q.Status != store.AskSent || !q.HadBy(h.Run) || q.GotAt == 0 {
		t.Fatalf("the first question: %+v", q)
	}
	if q := qByText(t, e, "dk-trust0001", "And where does it come from?"); q.Status != store.AskSent || q.DeliveryID == "" {
		t.Fatalf("the second one isn't on its way: %+v", q)
	}
	if pushes() != 1 {
		t.Fatalf("%d pushes", pushes())
	}
}

// On a laptop, its docket reports the run waiting on the trust question, and
// Try again goes to it as a trust answer, handed out while that run still
// waits.
func TestANewAgentAtTheTrustQuestionOnALaptop(t *testing.T) {
	ntfy, _ := fakeNtfy(t)
	e := newEnv(t, trustCfg(ntfy.URL))
	st := e.s.st
	e.captureStarts()
	st.LearnDir("mac", "/Users/c/app", "app", true)
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: "dk-trust0002", Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, "dk-trust0002", "What is this?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-trust0002")
	if h.Machine != "mac" {
		t.Fatalf("placed on %q (%s)", h.Machine, h.Status)
	}
	starts, _ := st.Starts("mac", "pending")
	for _, s := range starts {
		st.StartSent(s.ID)
		st.StartResult(s.ID, true, "")
	}
	e.s.ApplyTrustBlocked("mac", map[string]string{h.Run: "/Users/c/app"})
	q := qByText(t, e, "dk-trust0002", "What is this?")
	if f := onlyHelper(t, e, "dk-trust0002"); f.Status != store.HelpFailed || !strings.Contains(q.Error, "/Users/c/app") {
		t.Fatalf("reported waiting: %+v, %q", f, q.Error)
	}
	if err := e.s.Decide("dk-trust0002", Action{Kind: "ask-retry", To: q.ID}); err != nil {
		t.Fatal(err)
	}
	// Its report from before the answer doesn't fail it again.
	e.s.ApplyTrustBlocked("mac", map[string]string{h.Run: "/Users/c/app"})
	if now := onlyHelper(t, e, "dk-trust0002"); now.Status != store.HelpStarting || now.Run != h.Run {
		t.Fatalf("after Try again: %+v", now)
	}
	r := syncMac(t, e, nil)
	var trust []StartCmd
	for _, s := range r.Starts {
		if s.Op == "trust" {
			trust = append(trust, s)
		} else {
			t.Errorf("handed out %+v", s)
		}
	}
	if len(trust) != 1 || trust[0].Name != h.Run || trust[0].Idea != h.ID {
		t.Fatalf("handed out %+v", r.Starts)
	}
	// The answer didn't take: it fails again, saying why, and Try again
	// answers again.
	e.sendFrom(t, "mac", record.Record{Event: "session.trusted", Payload: json.RawMessage(`{"start_id":"` + trust[0].ID + `","ok":false,"error":"Claude is asking about /elsewhere"}`)})
	q = qByText(t, e, "dk-trust0002", "What is this?")
	if f := onlyHelper(t, e, "dk-trust0002"); f.Status != store.HelpFailed || f.Run != h.Run || !strings.Contains(q.Error, "/elsewhere") {
		t.Fatalf("after a failed answer: %+v; %q", f, q.Error)
	}
	if err := e.s.Decide("dk-trust0002", Action{Kind: "ask-retry", To: q.ID}); err != nil {
		t.Fatal(err)
	}
	if r := syncMac(t, e, nil); len(r.Starts) != 1 || r.Starts[0].Op != "trust" {
		t.Fatalf("handed out %+v", r.Starts)
	}
}

// A trust answer that doesn't go through fails it again, saying so. If its
// session is gone, Try again starts a new run instead.
func TestANewAgentsTrustAnswerThatFails(t *testing.T) {
	ntfy, _ := fakeNtfy(t)
	e := newEnv(t, trustCfg(ntfy.URL))
	st := e.s.st
	got := e.captureStarts()
	e.s.peekFn = func(ctx context.Context, m Machine, name string) (sessions.Peek, error) {
		return sessions.Peek{State: "trust", Dir: "/w"}, nil
	}
	answer := errors.New("ssh: connection refused")
	e.s.trustFn = func(ctx context.Context, m Machine, name, dir string) error { return answer }
	st.UpsertItem(store.Item{ID: "dk-trust0003", Kind: "issue", Source: "cli", Title: "x", Project: "newproj"})
	mustAsk(t, e, "dk-trust0003", "What is this?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-trust0003")
	startedAgo(e, h, time.Minute)
	e.s.helpTick(e.ctx)
	q := qByText(t, e, "dk-trust0003", "What is this?")
	if err := e.s.Decide("dk-trust0003", Action{Kind: "ask-retry", To: q.ID}); err == nil {
		t.Fatal("no error")
	}
	q = qByText(t, e, "dk-trust0003", "What is this?")
	if f := onlyHelper(t, e, "dk-trust0003"); f.Status != store.HelpFailed || f.Run != h.Run || q.Status != store.AskFailed || !strings.Contains(q.Error, "connection refused") {
		t.Fatalf("after a failed answer: %+v; %+v", f, q)
	}
	// Still there to answer: Try again answers once more, and finds it gone.
	answer = errors.New(sessions.GoneMsg)
	if err := e.s.Decide("dk-trust0003", Action{Kind: "ask-retry", To: q.ID}); err == nil {
		t.Fatal("no error")
	}
	if len(*got) != 1 {
		t.Fatalf("started a new run: %d starts", len(*got))
	}
	// Gone: Try again starts a new run.
	q = qByText(t, e, "dk-trust0003", "What is this?")
	if err := e.s.Decide("dk-trust0003", Action{Kind: "ask-retry", To: q.ID}); err != nil {
		t.Fatal(err)
	}
	e.s.helpTick(e.ctx)
	if now := onlyHelper(t, e, "dk-trust0003"); len(*got) != 2 || now.Run == h.Run || now.Status != store.HelpStarting {
		t.Fatalf("after the session went: %+v, %d starts", now, len(*got))
	}
}

// Try again on a question that failed for another reason tries that question
// again, as ever; so does one on a run docket has since stopped (a day on).
// Neither answers the trust question.
func TestTryAgainThatIsntATrustAnswer(t *testing.T) {
	for _, how := range []string{"older", "stopped"} {
		t.Run(how, func(t *testing.T) {
			ntfy, _ := fakeNtfy(t)
			e := newEnv(t, trustCfg(ntfy.URL))
			st := e.s.st
			got := e.captureStarts()
			e.s.peekFn = func(ctx context.Context, m Machine, name string) (sessions.Peek, error) {
				return sessions.Peek{State: "trust", Dir: "/w"}, nil
			}
			trusted := 0
			e.s.trustFn = func(ctx context.Context, m Machine, name, dir string) error { trusted++; return nil }
			st.UpsertItem(store.Item{ID: "dk-trust0004", Kind: "issue", Source: "cli", Title: "x", Project: "newproj"})
			mustAsk(t, e, "dk-trust0004", "What is this?", askNew)
			e.s.helpTick(e.ctx)
			h := onlyHelper(t, e, "dk-trust0004")
			tap := qByText(t, e, "dk-trust0004", "What is this?")
			if how == "older" {
				st.DB.Exec(`UPDATE talk SET status='failed', error='docket lost touch with the agent that has it' WHERE id=?`, tap.ID)
				mustAsk(t, e, "dk-trust0004", "And now?", h.ID)
			}
			startedAgo(e, h, time.Minute)
			e.s.helpTick(e.ctx)
			if f := onlyHelper(t, e, "dk-trust0004"); f.Status != store.HelpFailed || st.TrustBlocked(f) == "" {
				t.Fatalf("setup: %+v", f)
			}
			if how == "stopped" {
				st.StopRun(h.Run, false)
				tap = qByText(t, e, "dk-trust0004", "What is this?")
			}
			if err := e.s.Decide("dk-trust0004", Action{Kind: "ask-retry", To: tap.ID}); err != nil {
				t.Fatal(err)
			}
			e.s.helpTick(e.ctx)
			if now := onlyHelper(t, e, "dk-trust0004"); trusted != 0 || len(*got) != 2 || now.Run == h.Run {
				t.Fatalf("trusted %d; %+v, %d starts", trusted, now, len(*got))
			}
		})
	}
}

// A trust answer that took, on a session that then never reports in (it's on
// some other screen): Try again starts a new session, as ever.
func TestTryAgainAfterATrustAnswerThatTook(t *testing.T) {
	ntfy, _ := fakeNtfy(t)
	e := newEnv(t, trustCfg(ntfy.URL))
	st := e.s.st
	got := e.captureStarts()
	screen := map[string]sessions.Peek{}
	e.s.peekFn = func(ctx context.Context, m Machine, name string) (sessions.Peek, error) { return screen[name], nil }
	trusted := 0
	e.s.trustFn = func(ctx context.Context, m Machine, name, dir string) error { trusted++; return nil }
	st.UpsertItem(store.Item{ID: "dk-zz8tr001", Kind: "issue", Source: "cli", Title: "x", Project: "newproj"})
	mustAsk(t, e, "dk-zz8tr001", "What is this?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-zz8tr001")
	screen[h.Run] = sessions.Peek{State: "trust", Dir: h.Dir}
	startedAgo(e, h, time.Minute)
	e.s.helpTick(e.ctx)
	q := qByText(t, e, "dk-zz8tr001", "What is this?")
	if err := e.s.Decide("dk-zz8tr001", Action{Kind: "ask-retry", To: q.ID}); err != nil || trusted != 1 {
		t.Fatalf("first Try again: %v trusted %d", err, trusted)
	}
	// Past the question, but it never reports in.
	screen[h.Run] = sessions.Peek{State: "running"}
	startedAgo(e, h, helpStartWithin+time.Minute)
	e.s.helpTick(e.ctx)
	f := onlyHelper(t, e, "dk-zz8tr001")
	q = qByText(t, e, "dk-zz8tr001", "What is this?")
	if f.Status != store.HelpFailed {
		t.Fatalf("setup: %+v", f)
	}
	for i := 0; i < 3; i++ {
		q = qByText(t, e, "dk-zz8tr001", "What is this?")
		if err := e.s.Decide("dk-zz8tr001", Action{Kind: "ask-retry", To: q.ID}); err != nil {
			t.Fatal(err)
		}
		e.s.helpTick(e.ctx)
		now := onlyHelper(t, e, "dk-zz8tr001")
		startedAgo(e, now, helpStartWithin+time.Minute)
		e.s.helpTick(e.ctx)
	}
	if len(*got) < 2 || trusted != 1 {
		t.Fatalf("Try again never started a new session: %d starts, trust answered %d times on the same run", len(*got), trusted)
	}
}

// A stop decided between Try again's check and its claim (stopUnseenRuns, a
// day on): the helper isn't put back to starting on a run being stopped.
func TestTryAgainDoesntResumeAStoppingRun(t *testing.T) {
	ntfy, _ := fakeNtfy(t)
	e := newEnv(t, trustCfg(ntfy.URL))
	st := e.s.st
	e.captureStarts()
	e.s.peekFn = func(ctx context.Context, m Machine, name string) (sessions.Peek, error) {
		return sessions.Peek{State: "trust", Dir: "/w"}, nil
	}
	st.UpsertItem(store.Item{ID: "dk-zz8tr003", Kind: "issue", Source: "cli", Title: "x", Project: "newproj"})
	mustAsk(t, e, "dk-zz8tr003", "What?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-zz8tr003")
	startedAgo(e, h, time.Minute)
	e.s.helpTick(e.ctx)
	f := onlyHelper(t, e, "dk-zz8tr003")
	if st.TrustBlocked(f) == "" {
		t.Fatal("setup")
	}
	st.StopRun(f.Run, false) // e.g. stopUnseenRuns, between the check and the claim
	ok := st.ResumeStart(f)
	if ok {
		t.Fatalf("helper put back to starting on a run docket is stopping")
	}
}

// How a laptop's trust answer for a new agent ends: it took (a later Try
// again starts afresh if the session still never reports in), the session
// was gone (Try again starts afresh), or the session reported in before the
// answer was handed out (it isn't).
func TestANewAgentsTrustAnswerOnALaptopEnds(t *testing.T) {
	for _, how := range []string{"took", "gone", "reported-in"} {
		t.Run(how, func(t *testing.T) {
			ntfy, _ := fakeNtfy(t)
			e := newEnv(t, trustCfg(ntfy.URL))
			st := e.s.st
			e.captureStarts()
			st.LearnDir("mac", "/Users/c/app", "app", true)
			wake(e, "mac")
			st.UpsertItem(store.Item{ID: "dk-trust0005", Kind: "issue", Source: "cli", Title: "x", Project: "app"})
			mustAsk(t, e, "dk-trust0005", "What is this?", askNew)
			e.s.helpTick(e.ctx)
			h := onlyHelper(t, e, "dk-trust0005")
			starts, _ := st.Starts("mac", "pending")
			for _, s := range starts {
				st.StartSent(s.ID)
				st.StartResult(s.ID, true, "")
			}
			e.s.ApplyTrustBlocked("mac", map[string]string{h.Run: "/Users/c/app"})
			q := qByText(t, e, "dk-trust0005", "What is this?")
			if err := e.s.Decide("dk-trust0005", Action{Kind: "ask-retry", To: q.ID}); err != nil {
				t.Fatal(err)
			}
			if how == "reported-in" {
				if err := st.RunSeen(h.ID, "sid-trust0005", "mac", h.Run); err != nil {
					t.Fatal(err)
				}
				if r := syncMac(t, e, nil); len(r.Starts) != 0 {
					t.Fatalf("handed out %+v", r.Starts)
				}
				return
			}
			r := syncMac(t, e, nil)
			if len(r.Starts) != 1 || r.Starts[0].Op != "trust" {
				t.Fatalf("handed out %+v", r.Starts)
			}
			res := `{"start_id":"` + r.Starts[0].ID + `","ok":true}`
			if how == "gone" {
				res = `{"start_id":"` + r.Starts[0].ID + `","ok":false,"error":"` + sessions.GoneMsg + `"}`
			}
			e.sendFrom(t, "mac", record.Record{Event: "session.trusted", Payload: json.RawMessage(res)})
			if how == "took" {
				// It never reports in after all.
				st.DB.Exec(`UPDATE helpers SET status='failed', error='its session on mac never reported in' WHERE id=?`, h.ID)
				st.DB.Exec(`UPDATE talk SET status='failed', error='its session on mac never reported in' WHERE via=?`, h.ID)
			}
			f := onlyHelper(t, e, "dk-trust0005")
			if f.Status != store.HelpFailed || st.TrustBlocked(f) != "" {
				t.Fatalf("after the answer: %+v, waits on %q", f, st.TrustBlocked(f))
			}
			q = qByText(t, e, "dk-trust0005", "What is this?")
			if err := e.s.Decide("dk-trust0005", Action{Kind: "ask-retry", To: q.ID}); err != nil {
				t.Fatal(err)
			}
			wake(e, "mac")
			e.s.helpTick(e.ctx)
			if now := onlyHelper(t, e, "dk-trust0005"); now.Run == h.Run {
				t.Fatalf("Try again didn't start afresh: %+v", now)
			}
		})
	}
}

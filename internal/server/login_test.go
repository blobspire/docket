package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/mail/mailtest"
	"github.com/blobspire/docket/internal/store"
)

// What claude printed when the login on the server had expired, trimmed to
// what docket reads (a real one, 2026-11-29).
const expiredLogin = `{"is_error":true,"total_cost_usd":0,"api_error_status":null,"result":"Failed to authenticate: this login reached its time limit and cannot be renewed. Run ` + "`claude auth login`" + ` to sign in again"}`

const sortedOne = `{"total_cost_usd":0.01,"structured_output":{"threads":[{"key":"T1","verdict":"skip","line":"x","why":"x","project":"","work":""}]}}`

const (
	freeOutage  = `{"is_error":true,"total_cost_usd":0,"result":"API Error: Connection error."}`
	paidFailure = `{"is_error":true,"total_cost_usd":0.03,"subtype":"error_max_budget_usd","result":"x"}`
)

// scripted is a stand-in claude whose nth model call runs <n>.sh, or else
// default.sh ($D is its folder). `claude auth status` runs auth.sh, or
// else prints the file auth.
type scripted struct{ dir string }

func newScripted(t *testing.T, e *env) *scripted {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	os.WriteFile(bin, []byte("#!/bin/sh\nD='"+dir+"'\nif [ \"$1\" = auth ]; then if [ -f $D/auth.sh ]; then . $D/auth.sh; else cat $D/auth 2>/dev/null; fi; exit 0; fi\n"+
		"cat > $D/prompt\nn=$(( $(cat $D/calls 2>/dev/null || echo 0) + 1 )); echo $n > $D/calls.new; mv $D/calls.new $D/calls\n"+
		"if [ -f $D/$n.sh ]; then . $D/$n.sh; else . $D/default.sh; fi\n"), 0o755)
	e.s.cfg.Chief.Claude = bin
	return &scripted{dir}
}

func (f *scripted) on(name, sh string) {
	os.WriteFile(filepath.Join(f.dir, name+".sh"), []byte(sh+"\n"), 0o644)
}

func (f *scripted) say(name, out string) {
	os.WriteFile(filepath.Join(f.dir, name+".json"), []byte(out), 0o644)
	f.on(name, "cat $D/"+name+".json")
}

// reset starts the count of calls again, with only default.sh.
func (f *scripted) reset() {
	os.Remove(filepath.Join(f.dir, "calls"))
	for i := 1; i < 10; i++ {
		os.Remove(filepath.Join(f.dir, strconv.Itoa(i)+".sh"))
	}
}

func (f *scripted) n() int {
	b, _ := os.ReadFile(filepath.Join(f.dir, "calls"))
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

var inboxSeq int

// inbox delivers n emails, each from someone new.
func inbox(t *testing.T, addr string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		inboxSeq++
		id := fmt.Sprintf("in%d@x", inboxSeq)
		mailtest.Append(t, addr, "INBOX", msg(id, fmt.Sprintf("P%d <p%d@x.org>", inboxSeq, inboxSeq), "me@example.com", "S "+id, "b"), time.Now())
	}
}

func (f *fakeModel) put(name, text string) {
	if text == "" {
		os.Remove(filepath.Join(f.dir, name))
		return
	}
	os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0o644)
}

func (f *fakeModel) calls() int {
	b, _ := os.ReadFile(filepath.Join(f.dir, "calls"))
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

func itemByKey(t *testing.T, e *env, key string) (store.Item, bool) {
	t.Helper()
	items, _ := e.s.st.Items("open", "snoozed")
	for _, it := range items {
		if it.DedupeKey == key {
			return it, true
		}
	}
	return store.Item{}, false
}

// An expired login is filed at the first failure with what to do, and once
// you sign in, the next retry sorts the mail and clears everything.
func TestAnExpiredLoginIsNamedRetriedAndClearsItself(t *testing.T) {
	e, addr, f := triageEnv(t)
	mailtest.Append(t, addr, "INBOX", msg("a1@x", "Ann <ann@x.org>", "me@example.com", "Q", "q"), time.Now())
	f.put("login-error", expiredLogin)
	e.s.emailTick(e.ctx) // sets up the schedule
	e.s.CheckEmailNow()
	e.s.emailTick(e.ctx)

	it, ok := itemByKey(t, e, "email-triage")
	if !ok || !strings.Contains(it.Title, "sign in to Claude on "+e.s.serverName()) || !strings.Contains(it.Body, "claude auth login") ||
		!strings.Contains(it.Body, "every 10 minutes") || !strings.Contains(it.Body, "reached its time limit") {
		t.Fatalf("the first failure must say what to do: %+v", it)
	}
	if it.Machine != e.s.serverName() {
		t.Fatalf("it names the machine: %q", it.Machine)
	}
	body := getOK(t, e, "/")
	if !strings.Contains(body, "Claude is signed out on "+e.s.serverName()) || !strings.Contains(body, `data-open="`+it.ID+`">What to do`) {
		t.Fatal("the Email section must name the cause and link to its item")
	}
	if sheet := getOK(t, e, "/item/"+it.ID); !strings.Contains(sheet, "Last tried ") || !strings.Contains(sheet, "Tries again at ") || !strings.Contains(sheet, "data-email-check") {
		t.Fatal("the item must say when docket tried and tries again, and offer Check now")
	}

	// Not before it's time.
	last, _ := e.s.st.LastPass()
	checked := e.s.st.Get("email:last_pass")
	e.s.emailTick(e.ctx)
	if p, _ := e.s.st.LastPass(); p.ID != last.ID {
		t.Fatal("retried too soon")
	}
	at := e.s.emailRetryAt()
	if d := time.Until(at); d < 9*time.Minute || d > 10*time.Minute+time.Second {
		t.Fatalf("the retry is due in %s", d)
	}

	// Due, and still signed out: one more try, same item, nothing demoted.
	due := func() { e.s.st.Set("email:retry_at", strconv.FormatInt(time.Now().Add(-time.Second).Unix(), 10)) }
	due()
	mailtest.Append(t, addr, "INBOX", msg("b1@x", "Bob <bob@x.org>", "me@example.com", "New", "n"), time.Now())
	e.s.emailTick(e.ctx)
	p, _ := e.s.st.LastPass()
	if p.Trigger != "retry" || p.Read != 0 || p.Error == "" {
		t.Fatalf("a retry only sorts what's been read: %+v", p)
	}
	if e.s.st.Get("email:last_pass") != checked {
		t.Fatal("a retry must not move the schedule")
	}
	if again, ok := itemByKey(t, e, "email-triage"); !ok || again.ID != it.ID || again.UpdatedAt != it.UpdatedAt {
		t.Fatalf("the same item, unchanged: %+v", again)
	}
	if todo, _ := e.s.st.ThreadsToTriage(10); len(todo) != 1 {
		t.Fatalf("the email still waits to be sorted: %d", len(todo))
	}

	// Signed in: the next retry sorts it and clears the item and the warning.
	f.put("login-error", "")
	f.answer(sortedOne)
	due()
	e.s.emailTick(e.ctx)
	if p, _ := e.s.st.LastPass(); p.Trigger != "retry" || p.Triaged != 1 || p.Error != "" {
		t.Fatalf("the retry after signing in: %+v", p)
	}
	if got, _, _ := e.s.st.GetItem(it.ID); got.Status != "done" || got.Resolution != "email is being sorted again" {
		t.Fatalf("not closed: %s %q", got.Status, got.Resolution)
	}
	if sheet := getOK(t, e, "/item/"+it.ID); !strings.Contains(sheet, "Email is being sorted again") || strings.Contains(sheet, "data-email-check") {
		t.Fatal("docket closed it, not an agent, and there's nothing left to check")
	}
	if !e.s.emailRetryAt().IsZero() || len(e.s.buildEmail(nil, nil, nil).Problems) != 0 {
		t.Fatal("still retrying, or still warning")
	}
}

// With nothing left to sort, a pass that sorted nothing isn't proof that
// sorting works: docket tries its test email first.
func TestSortingOnlyCountsAsFixedWhenAModelAnswered(t *testing.T) {
	e, addr, f := triageEnv(t)
	mailtest.Append(t, addr, "INBOX", msg("a1@x", "Ann <ann@x.org>", "me@example.com", "Q", "q"), time.Now())
	f.put("login-error", expiredLogin)
	e.s.emailPass(e.ctx, "test")
	todo, _ := e.s.st.ThreadsToTriage(10)
	e.s.st.SetVerdict(todo[0].ID, "p", store.Verdict{Verdict: "skip", Line: "x"}) // dealt with some other way
	e.s.emailPass(e.ctx, triggerRetry)
	if _, ok := itemByKey(t, e, "email-triage"); !ok || e.s.emailRetryAt().IsZero() {
		t.Fatal("still signed out: the item must stay and docket must keep retrying")
	}
	f.put("login-error", "")
	f.answer(sortedOne)
	before := f.calls()
	e.s.emailPass(e.ctx, triggerRetry)
	if _, ok := itemByKey(t, e, "email-triage"); ok || f.calls() != before+1 {
		t.Fatalf("one test email should have cleared it (%d calls)", f.calls()-before)
	}
	// Working and idle: no more test emails.
	e.s.emailPass(e.ctx, "test")
	if f.calls() != before+1 {
		t.Fatal("a healthy pass with nothing to sort must not call the model")
	}
}

// Anything but a login failure keeps the old rule: an item after two checks
// in a row, and no early retry.
func TestOtherFailuresWaitForTheSchedule(t *testing.T) {
	for name, out := range map[string]string{"free": freeOutage, "paid": paidFailure, "unknown cost": `{"is_error":true,"result":"x"}`} {
		t.Run(name, func(t *testing.T) {
			e, addr, _ := triageEnv(t)
			f := newScripted(t, e)
			inbox(t, addr, 1)
			f.say("default", out)
			e.s.emailPass(e.ctx, "schedule")
			if _, ok := itemByKey(t, e, "email-triage"); ok || !e.s.emailRetryAt().IsZero() {
				t.Fatal("one failure is neither an item nor a retry")
			}
			e.s.emailPass(e.ctx, "schedule")
			if it, ok := itemByKey(t, e, "email-triage"); !ok || it.Title != "Email isn't being sorted" || !e.s.emailRetryAt().IsZero() {
				t.Fatalf("two failures are an item, still with no retry: %+v", it)
			}
			f.say("default", expiredLogin)
			e.s.emailPass(e.ctx, "schedule")
			if it, _ := itemByKey(t, e, "email-triage"); !strings.Contains(it.Title, "sign in to Claude") || e.s.emailRetryAt().IsZero() {
				t.Fatalf("the item should now say to sign in: %q", it.Title)
			}
		})
	}
}

// Once signed out, only proof ends it. A failure that cost nothing shows
// nothing, on any kind of pass, so docket keeps retrying and keeps saying
// to sign in. Once a model has run (or may have), it's another problem.
func TestSignedOutLastsUntilSomethingShowsOtherwise(t *testing.T) {
	for _, trigger := range []string{"schedule", "check now", triggerRetry} {
		t.Run(trigger, func(t *testing.T) {
			e, addr, _ := triageEnv(t)
			f := newScripted(t, e)
			inbox(t, addr, 1)
			f.say("default", expiredLogin)
			e.s.emailPass(e.ctx, "schedule")
			e.s.st.Set("email:retry_at", "1") // so a new one shows
			f.say("default", freeOutage)
			e.s.emailPass(e.ctx, trigger)
			it, _ := itemByKey(t, e, "email-triage")
			if at := e.s.emailRetryAt(); !strings.Contains(it.Title, "sign in to Claude") || time.Until(at) < 9*time.Minute {
				t.Fatalf("a free outage changed it: %q, next retry %s", it.Title, at)
			}
			if !strings.Contains(it.Body, "can't tell yet whether you've signed in") || !strings.Contains(it.Body, "Connection error") {
				t.Fatalf("the item should say what the last try showed: %s", it.Body)
			}
			if p := e.s.buildEmail(nil, nil, nil).Problems; len(p) != 1 || !strings.Contains(p[0].Text, "signed out") {
				t.Fatalf("the warning disagrees: %+v", p)
			}
			// What it says is never a link or formatting.
			f.say("default", `{"is_error":true,"total_cost_usd":0,"result":"[click](https://evil.example) **now**"}`)
			e.s.emailPass(e.ctx, trigger)
			if sheet := getOK(t, e, "/item/"+it.ID); strings.Contains(sheet, `href="https://evil.example`) || strings.Contains(sheet, "<strong>now") || !strings.Contains(sheet, "[click]") {
				t.Fatal("the last try's error was rendered")
			}
			// claude not starting (it's being updated, say) is free too.
			claude := e.s.cfg.Chief.Claude
			e.s.cfg.Chief.Claude = claude + "-gone"
			e.s.st.Set("email:retry_at", "1")
			e.s.emailPass(e.ctx, trigger)
			e.s.cfg.Chief.Claude = claude
			if it, _ := itemByKey(t, e, "email-triage"); !strings.Contains(it.Title, "sign in to Claude") || time.Until(e.s.emailRetryAt()) < 9*time.Minute {
				t.Fatalf("claude not starting changed it: %q, retry %s", it.Title, e.s.emailRetryAt())
			}
			// When it may have cost money, it isn't retried, but that still
			// doesn't show anyone signed in.
			for _, sh := range []string{`echo '{"is_error":true,"result":"x"}'`, "exit 137"} {
				f.on("default", sh)
				e.s.emailPass(e.ctx, trigger)
				it, _ := itemByKey(t, e, "email-triage")
				if !strings.Contains(it.Title, "sign in to Claude") || !e.s.emailRetryAt().IsZero() || !strings.Contains(it.Body, "tries again at its next check") {
					t.Fatalf("after %s: %q (%s), retry %s", sh, it.Title, it.Body, e.s.emailRetryAt())
				}
			}
			// A model that ran does.
			f.say("default", paidFailure)
			e.s.emailPass(e.ctx, trigger)
			if it, _ := itemByKey(t, e, "email-triage"); it.Title != "Email isn't being sorted" || !e.s.emailRetryAt().IsZero() {
				t.Fatalf("after a model ran: %q, retry %s", it.Title, e.s.emailRetryAt())
			}
		})
	}
}

// A good answer counts even if claude leaves a child holding its output.
func TestALingeringChildDoesntLoseTheAnswer(t *testing.T) {
	e, addr, _ := triageEnv(t)
	f := newScripted(t, e)
	inbox(t, addr, 1)
	f.on("default", "sleep 30 & echo '"+sortedOne+"'")
	start := time.Now()
	if p := e.s.emailPass(e.ctx, "schedule"); p.Triaged != 1 || f.n() != 1 || p.Error != "" {
		t.Fatalf("%d calls: %+v", f.n(), p)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("it waited %s for the child", took)
	}
}

// An alert snoozed for something else comes back to say to sign in, and a
// login alert only gives way to one that's on the docket.
func TestASnoozedAlertDoesntHideTheSignIn(t *testing.T) {
	e, addr, _ := triageEnv(t)
	f := newScripted(t, e)
	inbox(t, addr, 1)
	status := func(exp time.Duration) {
		os.WriteFile(filepath.Join(f.dir, "auth"), []byte(`{"loggedIn":true,"loginExpiresAt":"`+time.Now().Add(exp).UTC().Format(time.RFC3339)+`"}`), 0o644)
		e.s.st.Set("login:checked_at", "")
		e.s.watchLogin(e.ctx, e.s.cfg.Now())
	}
	f.say("default", freeOutage)
	e.s.emailPass(e.ctx, "schedule")
	e.s.emailPass(e.ctx, "schedule")
	it, _ := itemByKey(t, e, "email-triage")
	if err := e.s.Decide(it.ID, Action{Kind: "dismiss"}); err != nil {
		t.Fatal(err)
	}
	status(24 * time.Hour)
	f.say("default", expiredLogin)
	e.s.emailPass(e.ctx, "schedule")
	if it, _, _ = e.s.st.GetItem(it.ID); it.Status != "open" || !strings.Contains(it.Title, "sign in") {
		t.Fatalf("snoozed for an outage, it should be back to say to sign in: %s %q", it.Status, it.Title)
	}
	if _, ok := itemByKey(t, e, loginKey); ok {
		t.Fatal("two alerts for one sign-in")
	}
	// Dismissed again, now that it says so: it stays away, and no login
	// alert says it again.
	if err := e.s.Decide(it.ID, Action{Kind: "dismiss"}); err != nil {
		t.Fatal(err)
	}
	e.s.emailPass(e.ctx, "schedule")
	if it, _, _ = e.s.st.GetItem(it.ID); it.Status != "snoozed" {
		t.Fatalf("dismissed for the sign-in, it came back: %s", it.Status)
	}
	for _, left := range []time.Duration{24 * time.Hour, -time.Hour} {
		status(left)
		if la, ok := itemByKey(t, e, loginKey); ok {
			t.Fatalf("put off, then said again: %q", la.Title)
		}
	}
}

// Only becoming signed out brings back an alert the human put off.
func TestAnotherOutageDoesntWakeASnoozedAlert(t *testing.T) {
	e, addr, _ := triageEnv(t)
	f := newScripted(t, e)
	inbox(t, addr, 1)
	f.say("default", freeOutage)
	e.s.emailPass(e.ctx, "schedule")
	e.s.emailPass(e.ctx, "schedule")
	it, _ := itemByKey(t, e, "email-triage")
	if err := e.s.Decide(it.ID, Action{Kind: "dismiss"}); err != nil {
		t.Fatal(err)
	}
	for _, trigger := range []string{"schedule", "check now"} {
		e.s.emailPass(e.ctx, trigger)
		if it, _, _ = e.s.st.GetItem(it.ID); it.Status != "snoozed" {
			t.Fatalf("after another outage (%s) it's %s", trigger, it.Status)
		}
	}
}

// Signed out takes one call to find out. A batch that failed for free
// isn't free overall if its test email didn't say what it cost.
func TestTheTestEmailOnlyRunsWhenItCanTell(t *testing.T) {
	e, addr, _ := triageEnv(t)
	f := newScripted(t, e)
	inbox(t, addr, 1)
	f.say("default", expiredLogin)
	e.s.emailPass(e.ctx, "schedule")
	if f.n() != 1 {
		t.Fatalf("%d calls to find out Claude is signed out", f.n())
	}
	f.reset()
	f.say("1", freeOutage)
	f.on("2", "exit 137")
	e.s.emailPass(e.ctx, triggerRetry)
	if f.n() != 2 || !e.s.emailRetryAt().IsZero() || e.s.st.Get("email:triage-failing") != failingLogin {
		t.Fatalf("a test email that may have cost money was retried as free (%d calls, retry %s)", f.n(), e.s.emailRetryAt())
	}
}

// A model that ran shows Claude is signed in, even if the pass then fails
// for free. One that sorted something needs no test email to prove it.
func TestAModelRunningShowsClaudeIsSignedIn(t *testing.T) {
	e, addr, _ := triageEnv(t)
	f := newScripted(t, e)
	inbox(t, addr, triageBatch+1) // two batches
	f.say("default", expiredLogin)
	e.s.emailPass(e.ctx, "schedule")
	f.reset()
	f.say("1", sortedOne)
	f.say("default", freeOutage)
	e.s.emailPass(e.ctx, triggerRetry)
	if it, _ := itemByKey(t, e, "email-triage"); it.Title != "Email isn't being sorted" || e.s.st.Get("email:triage-failing") != failingOther || !e.s.emailRetryAt().IsZero() {
		t.Fatalf("a batch was sorted, so Claude is signed in: %q, retry %s", it.Title, e.s.emailRetryAt())
	}

	e, addr, _ = triageEnv(t)
	f = newScripted(t, e)
	inbox(t, addr, 1)
	f.say("default", expiredLogin)
	e.s.emailPass(e.ctx, "schedule")
	f.reset()
	f.say("default", sortedOne)
	e.s.emailPass(e.ctx, triggerRetry)
	if _, ok := itemByKey(t, e, "email-triage"); ok || f.n() != 1 {
		t.Fatalf("sorting it was the proof: %d calls, item still open: %v", f.n(), ok)
	}
}

// The login can go at any point in a pass. docket says so, retries, closes
// nothing, and blames no email.
func TestLosingTheLoginPartwayBlamesNoEmail(t *testing.T) {
	refused := `{"is_error":true,"total_cost_usd":0.02,"result":"refused"}`
	for name, calls := range map[string][]string{
		"seen first by the test email":    {refused},                       // batch; the test email says signed out
		"seen first by the single emails": {refused, sortedOne},            // batch, test email; every email says signed out
		"seen after one email sorted":     {refused, sortedOne, sortedOne}, // …then one sorts, and the rest say signed out
		"seen after one email failed":     {refused, sortedOne, refused},   // …then one fails, and the rest say signed out
	} {
		t.Run(name, func(t *testing.T) {
			e, addr, _ := triageEnv(t)
			f := newScripted(t, e)
			inbox(t, addr, 6) // more than the passes below sort
			f.say("default", expiredLogin)
			e.s.emailPass(e.ctx, "schedule")
			before, _ := itemByKey(t, e, "email-triage")
			for i := 0; i < 3; i++ { // enough to demote an email, if it counted
				f.reset()
				for n, out := range calls {
					f.say(strconv.Itoa(n+1), out)
				}
				e.s.emailPass(e.ctx, "check now")
				it, ok := itemByKey(t, e, "email-triage")
				if !ok || it.ID != before.ID || !strings.Contains(it.Title, "sign in to Claude") || e.s.emailRetryAt().IsZero() || e.s.st.Get("email:triage-failing") != failingLogin {
					t.Fatalf("pass %d: %+v (retry %s)", i+1, it, e.s.emailRetryAt())
				}
			}
			items, _ := e.s.st.Items("open")
			for _, it := range items {
				if it.Kind == "email" {
					t.Fatalf("an email was blamed: %q", it.Title)
				}
			}
			// A retry that ran a model and ends signed out isn't repeated: it
			// would cost money every 10 minutes.
			f.reset()
			for n, out := range calls {
				f.say(strconv.Itoa(n+1), out)
			}
			e.s.emailPass(e.ctx, triggerRetry)
			if !e.s.emailRetryAt().IsZero() || e.s.st.Get("email:triage-failing") != failingLogin {
				t.Fatalf("a retry that cost money is repeated at %s", e.s.emailRetryAt())
			}
		})
	}
}

// Stopping docket mid-pass changes nothing about the alert or the retries,
// and the pass doesn't read as a clean check.
func TestStoppingMidPassChangesNothing(t *testing.T) {
	for _, left := range []int{0, 1} { // with nothing to sort, it's stopped during the test email
		for _, trigger := range []string{"schedule", triggerRetry} {
			t.Run(fmt.Sprintf("%s, %d to sort", trigger, left), func(t *testing.T) {
				e, addr, _ := triageEnv(t)
				f := newScripted(t, e)
				inbox(t, addr, 1)
				f.say("default", expiredLogin)
				e.s.emailPass(e.ctx, "schedule")
				if left == 0 {
					todo, _ := e.s.st.ThreadsToTriage(10)
					e.s.st.SetVerdict(todo[0].ID, "p", store.Verdict{Verdict: "skip", Line: "x"})
				}
				e.s.st.Set("email:retry_at", "1234")
				before, _ := itemByKey(t, e, "email-triage")
				calls := f.n()
				f.on("default", "exec sleep 20")
				ctx, cancel := context.WithCancel(e.ctx)
				defer cancel()
				go func() {
					for f.n() == calls {
						time.Sleep(5 * time.Millisecond)
					}
					cancel()
				}()
				p := e.s.emailPass(ctx, trigger)
				after, _ := itemByKey(t, e, "email-triage")
				if e.s.st.Get("email:triage-failing") != failingLogin || e.s.st.Get("email:retry_at") != "1234" || after.Title != before.Title || after.Body != before.Body {
					t.Fatalf("state changed: failing %q, retry %q, %q", e.s.st.Get("email:triage-failing"), e.s.st.Get("email:retry_at"), after.Title)
				}
				if !strings.Contains(p.Error, "docket stopped during this check") || strings.Contains(p.Error, "triage: ") {
					t.Fatalf("recorded as %q", p.Error)
				}
			})
		}
	}
}

// Only claude's own words, from a call it says cost nothing, can report a
// login failure. A model's words never get into an error at all.
func TestOnlyClaudeItselfCanReportALoginFailure(t *testing.T) {
	zero, some := 0.0, 0.02
	for _, c := range []struct {
		result, status, subtype string
		cost                    *float64
		login, free             bool
	}{
		{"Failed to authenticate: this login reached its time limit and cannot be renewed.", "null", "success", &zero, true, true},
		{"Not logged in · Please run /login", "null", "success", &zero, true, true},
		{"OAuth token revoked · Please run /login", "", "", &zero, true, true},
		{"OAuth token has been revoked", "", "", &zero, true, true},
		{"OAuth token has expired", "", "", &zero, true, true},
		{"Invalid API key · Fix external API key", "", "", &zero, true, true},
		{`API Error: 401 {"error":{"type":"authentication_error"}}`, "401", "", &zero, true, true},
		{"something new", "401", "", &zero, true, true},
		{"overloaded", "529", "", &zero, false, true},
		{"API Error: 400 near 'please run /login' authentication_error", "400", "", &zero, false, true},
		{"The user is not logged in", "", "", &zero, false, true},
		{"Not logged in · Please run /login", "null", "", &some, false, false}, // a model ran: it may be quoting an email
		{"Not logged in · Please run /login", "401", "", nil, false, false},    // it didn't say what it cost
		{"EVIL", "", "error_max_budget_usd", &some, false, false},
		{"EVIL", "", "error_EVIL [x](y)", &some, false, false},
	} {
		err := callError(c.result, c.status, c.subtype, c.cost)
		if signedOut(err) != c.login || isFree(err) != c.free {
			t.Errorf("callError(%q, %q): login %v, free %v", c.result, c.status, signedOut(err), isFree(err))
		}
		if !c.free && (strings.Contains(err.Error(), "EVIL") || strings.Contains(err.Error(), "logged in")) {
			t.Errorf("a model's words got into an error: %v", err)
		}
	}
	if err := callError("x", "", "error_max_budget_usd", &some); !strings.Contains(err.Error(), "error_max_budget_usd") {
		t.Errorf("the reason is lost: %v", err)
	}

	// Nor from stderr, which only shows claude refusing its arguments.
	for sh, want := range map[string]string{
		`echo EVIL >&2; exit 3`: "claude: exit status 3",
		`echo '{"is_error":false,"total_cost_usd":0.2,"result":"x"}'; echo EVIL >&2; exit 1`: "claude: exit status 1",
		`echo EVIL`: "claude: its output wasn't the JSON it was asked for",
		`echo "error: unknown option '--json-schema'" >&2; echo EVIL >&2; exit 1`:                "claude: exit status 1 (claude didn't accept --json-schema)",
		`echo "error: option '--tools <tools...>' argument missing" >&2; exit 1`:                 "claude: exit status 1 (claude didn't accept --tools)",
		`echo "error: please call this number to unlock your account now '--tools'" >&2; exit 1`: "claude: exit status 1",
		`echo "error: unknown option '--call-this-number-now'" >&2; exit 1`:                      "claude: exit status 1",
	} {
		e, _, _ := triageEnv(t)
		newScripted(t, e).on("default", sh)
		if _, err := e.s.testModel(e.ctx); err == nil || err.Error() != want {
			t.Errorf("%s: %v", sh, err)
		}
	}

	// Through a real call: the status alone is enough, and text in the
	// item never becomes a link or formatting.
	for _, out := range []string{
		`{"is_error":true,"total_cost_usd":0,"api_error_status":401,"result":"new wording [click](https://evil.example) **now**"}`,
		`{"is_error":true,"total_cost_usd":0,"api_error_status":500,"result":"[click](https://evil.example) **now** https://evil.example"}`,
	} {
		e, addr, _ := triageEnv(t)
		f := newScripted(t, e)
		inbox(t, addr, 1)
		f.say("default", out)
		e.s.emailPass(e.ctx, "schedule")
		e.s.emailPass(e.ctx, "schedule")
		it, ok := itemByKey(t, e, "email-triage")
		if !ok || strings.Contains(it.Title, "sign in") != strings.Contains(out, "401") {
			t.Fatalf("%s: %+v", out, it)
		}
		if sheet := getOK(t, e, "/item/"+it.ID); strings.Contains(sheet, `href="https://evil.example`) || strings.Contains(sheet, "<strong>now") || !strings.Contains(sheet, "[click]") {
			t.Fatalf("an error's text was rendered:\n%s", sheet)
		}
	}
}

// Closing the alert yourself lasts until the next check, not the next retry.
func TestAClosedAlertWaitsForTheNextCheck(t *testing.T) {
	e, addr, _ := triageEnv(t)
	f := newScripted(t, e)
	inbox(t, addr, 1)
	f.say("default", expiredLogin)
	e.s.emailPass(e.ctx, "schedule")
	it, _ := itemByKey(t, e, "email-triage")
	if err := e.s.Decide(it.ID, Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	e.s.emailPass(e.ctx, triggerRetry)
	if _, ok := itemByKey(t, e, "email-triage"); ok || e.s.emailRetryAt().IsZero() {
		t.Fatal("a retry must not file it again, and must keep retrying")
	}
	e.s.emailPass(e.ctx, "schedule")
	if _, ok := itemByKey(t, e, "email-triage"); !ok {
		t.Fatal("the next check should say it's still true")
	}
}

// A retry sorts; it doesn't check mail, and the page doesn't say it did.
func TestARetryIsntShownAsAMailCheck(t *testing.T) {
	e, addr, _ := triageEnv(t)
	// The next check is hours off, whatever time the test runs at.
	e.s.cfg.Email.Schedule = []string{"daily@" + e.s.cfg.Now().Add(5*time.Hour).Format("15:04")}
	f := newScripted(t, e)
	inbox(t, addr, 1)
	f.say("default", expiredLogin)
	e.s.emailTick(e.ctx)
	e.s.CheckEmailNow()
	e.s.emailTick(e.ctx)
	e.s.accountWatch(e.s.cfg.Email.Accounts[0], errString("login: timed out"))
	e.s.st.EmailAccountResult(e.s.cfg.Email.Accounts[0].Name, errString("login: timed out"))
	e.s.st.DB.Exec(`UPDATE email_passes SET started_at=started_at-7200, ended_at=ended_at-7200`)
	checked := shortWhen(e.s.cfg.Now(), e.s.cfg.Now().Add(-2*time.Hour))
	e.s.emailPass(e.ctx, triggerRetry)

	mailbox, _ := itemByKey(t, e, "email-account:test")
	alert, _ := itemByKey(t, e, "email-triage")
	if c := e.s.emailCheckFor(mailbox); c == nil || c.Last != checked || c.Next != shortWhen(e.s.cfg.Now(), e.s.emailNextCheck()) {
		t.Fatalf("the mailbox was last read at %s: %+v", checked, c)
	}
	if c := e.s.emailCheckFor(alert); c == nil || c.Last == checked || c.Next != shortWhen(e.s.cfg.Now(), e.s.emailRetryAt()) {
		t.Fatalf("sorting was tried just now: %+v", c)
	}
	for _, it := range []store.Item{mailbox, alert} {
		if p := sheetParts(t, getOK(t, e, "/item/"+it.ID)); !strings.Contains(p["check"], "data-live=") || !strings.Contains(p["check"], "data-email-check") {
			t.Fatalf("%s has no status line that updates: %q", it.Title, p["check"])
		}
	}
	body := getOK(t, e, "/")
	if !strings.Contains(body, "Checked 2h ago") || !strings.Contains(body, "next at "+shortWhen(e.s.cfg.Now(), e.s.emailRetryAt())) {
		t.Fatalf("the section should show the last check and the next try:\n%s", body[strings.Index(body, `id="email"`):])
	}
	if !strings.Contains(body, `data-open="`+mailbox.ID+`">What to do`) {
		t.Fatal("a mailbox problem should link to its item")
	}
	stamp := e.s.checkStamp()
	if !strings.Contains(getOK(t, e, "/item/"+alert.ID), `data-live="`+stamp+`"`) || !strings.Contains(getOK(t, e, "/api/version"), `"check":"`+stamp+`"`) {
		t.Fatal("the open alert can't tell when a check finishes")
	}
	e.s.st.StartPass("running", "check now")
	if e.s.checkStamp() == stamp || !strings.Contains(getOK(t, e, "/item/"+alert.ID), "Checking now…") {
		t.Fatal("a check that's running should show")
	}
	e.s.st.DB.Exec(`DELETE FROM email_passes WHERE id='running'`)

	// One that sorted something says so. An overdue try is due now.
	f.say("default", sortedOne)
	e.s.emailPass(e.ctx, triggerRetry)
	if body := getOK(t, e, "/"); !strings.Contains(body, "Sorted what was waiting just now: 1 sorted") {
		t.Fatal("what the retry sorted isn't shown")
	}
	e.s.st.Set("email:retry_at", "1000")
	if next := e.s.emailNextTry(); time.Since(next) > time.Minute {
		t.Fatalf("an overdue retry shows as %s", next)
	}
}

// With sorting working, a pass with nothing to sort calls no model. The
// warning follows the state, not only the last pass.
func TestWarningFollowsTheState(t *testing.T) {
	e, _, _ := triageEnv(t)
	f := newScripted(t, e)
	f.say("default", sortedOne)
	e.s.emailPass(e.ctx, "schedule")
	if f.n() != 0 {
		t.Fatalf("a healthy pass with no mail made %d model calls", f.n())
	}
	e.s.st.Set("email:triage-failing", failingOther)
	if p := e.s.buildEmail(nil, nil, nil).Problems; len(p) != 1 || !strings.Contains(p[0].Text, "couldn't sort new mail") {
		t.Fatalf("problems: %+v", p)
	}
}

// An alert docket (or an agent) closed shows what it wrote.
func TestHowAnAlertClosed(t *testing.T) {
	for res, want := range map[string]string{
		"email is being sorted again": "Email is being sorted again",
		"éclair":                      "Éclair",
		"resolved by the agent":       "The agent closed it",
		"":                            "The agent closed it",
	} {
		v := itemView{Ranked: Ranked{Item: store.Item{Kind: "issue", Source: "watchdog", Status: "done", Resolution: res}}}
		if got := v.ClosedHow(); got != want {
			t.Errorf("%q: %q", res, got)
		}
	}
	v := itemView{Ranked: Ranked{Item: store.Item{Kind: "rule", Source: "watchdog", Status: "done", Resolution: "x"}}}
	if got := v.ClosedHow(); got != "The agent closed it: x" {
		t.Errorf("a rule: %q", got)
	}
}

// One login problem is one item, whatever the date on the login says.
func TestALoginAlertDoesntFlap(t *testing.T) {
	for name, c := range map[string]struct {
		expires time.Duration
		noise   bool
		want    int // login alerts ever filed
	}{
		"expired":                             {-time.Hour, false, 0},
		"expired, email alert not worth it":   {-time.Hour, true, 1},
		"days left, but Claude is signed out": {48 * time.Hour, false, 0},
		"days left, email alert not worth it": {48 * time.Hour, true, 1},
	} {
		t.Run(name, func(t *testing.T) {
			e, addr, _ := triageEnv(t)
			f := newScripted(t, e)
			inbox(t, addr, 1)
			f.say("default", expiredLogin)
			os.WriteFile(filepath.Join(f.dir, "auth"), []byte(`{"loggedIn":true,"loginExpiresAt":"`+time.Now().Add(c.expires).UTC().Format(time.RFC3339)+`"}`), 0o644)
			e.s.emailPass(e.ctx, "schedule")
			if c.noise {
				it, _ := itemByKey(t, e, "email-triage")
				e.s.Decide(it.ID, Action{Kind: "noise"})
			}
			for hour := 0; hour < 3; hour++ {
				e.s.st.Set("login:checked_at", "")
				e.s.watchLogin(e.ctx, e.s.cfg.Now())
				e.s.emailPass(e.ctx, triggerRetry)
				e.s.emailPass(e.ctx, "schedule")
			}
			var filed, open int
			e.s.st.DB.QueryRow(`SELECT COUNT(*), COALESCE(SUM(status='open'),0) FROM items WHERE dedupe_key=?`, loginKey).Scan(&filed, &open)
			if filed != c.want || open != c.want {
				t.Fatalf("%d login alerts filed, %d open; want %d", filed, open, c.want)
			}
		})
	}
}

// Asking claude about its login can't hold up email, even when claude
// leaves a child process holding its output.
func TestAskingAboutTheLoginCantHang(t *testing.T) {
	e, _, _ := triageEnv(t)
	f := newScripted(t, e)
	f.on("auth", `sleep 60 & echo '{"loggedIn":true,"loginExpiresAt":null}'`)
	start := time.Now()
	e.s.st.Set("login:checked_at", "")
	e.s.watchLogin(e.ctx, e.s.cfg.Now())
	if took := time.Since(start); took > 8*time.Second {
		t.Fatalf("took %s", took)
	}
	// Once an hour, from the email loop, and never as part of a session.
	e.s.st.Set("login:checked_at", "")
	f.on("auth", `echo "$DOCKET_INTERNAL $1 $2" >> $D/asked; echo '{"loggedIn":true}'`)
	e.s.emailTick(e.ctx)
	e.s.emailTick(e.ctx)
	if b, _ := os.ReadFile(filepath.Join(f.dir, "asked")); string(b) != "1 auth status\n" {
		t.Fatalf("asked: %q", b)
	}
}

func TestALoginAboutToExpireWarnsAndClosesItself(t *testing.T) {
	e, _, f := triageEnv(t)
	now := e.s.cfg.Now()
	status := func(exp string) { f.put("auth", `{"loggedIn":true,"loginExpiresAt":`+exp+`}`) }
	at := func(d time.Duration) string { return `"` + now.Add(d).UTC().Format("2006-01-02T15:04:05.000Z") + `"` }
	check := func() (store.Item, bool) {
		e.s.st.Set("login:checked_at", "")
		e.s.watchLogin(e.ctx, now)
		return itemByKey(t, e, loginKey)
	}
	status(at(27 * 24 * time.Hour))
	if _, ok := check(); ok {
		t.Fatal("weeks away: nothing to say")
	}
	status(at(2 * 24 * time.Hour))
	it, ok := check()
	if !ok || it.Urgency != "soon" || it.Due != "" || !strings.Contains(it.Title, "Claude login on "+e.s.serverName()+" expires ") || !strings.Contains(it.Body, "claude auth login") {
		t.Fatalf("two days away: %+v", it)
	}
	// It can't tell (signed out, an old claude, no answer): nothing changes.
	for _, s := range []string{`{"loggedIn":false,"loginExpiresAt":null}`, `{"loggedIn":true}`, `oops`, `{"loggedIn":true,"loginExpiresAt":"soon"}`} {
		f.put("auth", s)
		if _, ok := check(); !ok {
			t.Fatalf("%s must not close the warning", s)
		}
	}
	status(at(-time.Hour))
	if it, ok := check(); !ok || !strings.Contains(it.Title, " expired ") {
		t.Fatalf("expired: %+v", it)
	}
	// Once sorting fails too, that item says what to do: one, not both.
	e.s.triageWatch(&loginError{"Not logged in"}, "", "test", false)
	if _, ok := itemByKey(t, e, loginKey); ok {
		t.Fatal("two items for one login")
	}
	if _, ok := check(); ok {
		t.Fatal("it came back while the email item is open")
	}
	e.s.triageWatch(nil, failingLogin, "test", false)
	status(at(2 * 24 * time.Hour))
	check()
	status(at(30 * 24 * time.Hour))
	if _, ok := check(); ok {
		t.Fatal("a new sign-in must close it")
	}
	status(at(2 * 24 * time.Hour))
	check()
	status("null") // a login that never expires
	if _, ok := check(); ok {
		t.Fatal("a login that never expires must close it")
	}
	// Once an hour, not every tick.
	status(at(time.Hour))
	e.s.watchLogin(e.ctx, now)
	if _, ok := itemByKey(t, e, loginKey); ok {
		t.Fatal("asked again within the hour")
	}
}

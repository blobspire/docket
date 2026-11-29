package server

import (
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
	if sheet := getOK(t, e, "/item/"+it.ID); !strings.Contains(sheet, "It cleared: email is being sorted again") || strings.Contains(sheet, "data-email-check") {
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

// Anything but a login failure keeps the old rule (two checks, the normal
// schedule), and a retry goes on through a free outage but stops once
// failing costs money.
func TestOnlyFreeFailuresAreRetriedSoon(t *testing.T) {
	e, addr, f := triageEnv(t)
	mailtest.Append(t, addr, "INBOX", msg("a1@x", "Ann <ann@x.org>", "me@example.com", "Q", "q"), time.Now())
	f.put("login-error", `{"is_error":true,"total_cost_usd":0,"result":"overloaded"}`)
	e.s.emailPass(e.ctx, "test")
	if _, ok := itemByKey(t, e, "email-triage"); ok || !e.s.emailRetryAt().IsZero() {
		t.Fatal("one outage is neither an item nor a retry")
	}
	e.s.emailPass(e.ctx, "test")
	if it, ok := itemByKey(t, e, "email-triage"); !ok || it.Title != "Email isn't being sorted" {
		t.Fatalf("two outages are an item: %+v", it)
	}
	f.put("login-error", expiredLogin)
	e.s.emailPass(e.ctx, "test")
	if it, _ := itemByKey(t, e, "email-triage"); !strings.Contains(it.Title, "sign in to Claude") {
		t.Fatalf("the item should now say to sign in: %q", it.Title)
	}
	f.put("login-error", `{"is_error":true,"total_cost_usd":0,"result":"overloaded"}`)
	e.s.emailPass(e.ctx, triggerRetry)
	if e.s.emailRetryAt().IsZero() {
		t.Fatal("a free outage during retries keeps them going")
	}
	f.put("login-error", `{"is_error":true,"total_cost_usd":0.03,"result":"hit the budget"}`)
	e.s.emailPass(e.ctx, triggerRetry)
	if !e.s.emailRetryAt().IsZero() {
		t.Fatal("a failure that costs money must wait for the schedule")
	}
}

// Text a model wrote can never pass for a login failure.
func TestOnlyClaudeItselfCanReportALoginFailure(t *testing.T) {
	for _, c := range []struct {
		result, status string
		cost           float64
		want           bool
	}{
		{"Failed to authenticate: this login reached its time limit and cannot be renewed.", "null", 0, true},
		{"Not logged in · Please run /login", "null", 0, true},
		{"OAuth token revoked · Please run /login", "", 0, true},
		{"Invalid API key · Fix external API key", "", 0, true},
		{`API Error: 401 {"type":"error","error":{"type":"authentication_error"}}`, "401", 0, true},
		{"something new", "401", 0, true},
		{"Not logged in · Please run /login", "null", 0.02, false}, // a model ran: it may be quoting an email
		{"overloaded", "529", 0, false},
		{"The user is not logged in to their bank", "", 0, false},
		{"", "", 0, false},
	} {
		if got := isLoginFailure(c.result, c.status, c.cost); got != c.want {
			t.Errorf("isLoginFailure(%q, %q, %v) = %v", c.result, c.status, c.cost, got)
		}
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
	if !ok || it.Urgency != "soon" || it.Due == "" || !strings.Contains(it.Title, "Claude login on "+e.s.serverName()+" expires ") || !strings.Contains(it.Body, "claude auth login") {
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
	e.s.triageWatch(&loginError{"Not logged in"}, "", "test", 0)
	if _, ok := itemByKey(t, e, loginKey); ok {
		t.Fatal("two items for one login")
	}
	if _, ok := check(); ok {
		t.Fatal("it came back while the email item is open")
	}
	e.s.triageWatch(nil, failingLogin, "test", 0)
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

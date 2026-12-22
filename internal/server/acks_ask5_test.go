package server

// Review round 16: each test failed before its fix, or covers a rule no
// other test did.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

func r16TrustSetup(t *testing.T, item string) (*env, store.Helper, store.Talk) {
	ntfy, _ := fakeNtfy(t)
	e := newEnv(t, trustCfg(ntfy.URL))
	st := e.s.st
	e.captureStarts()
	st.LearnDir("mac", "/Users/c/app", "app", true)
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: item, Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, item, "What is this?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, item)
	starts, _ := st.Starts("mac", "pending")
	for _, s := range starts {
		st.StartSent(s.ID)
		st.StartResult(s.ID, true, "")
	}
	e.s.ApplyTrustBlocked("mac", map[string]string{h.Run: "/Users/c/app"})
	return e, h, qByText(t, e, item, "What is this?")
}

func r16Starts(e *env, id string) string {
	ss, _ := e.s.st.StartsForIdea(id)
	var all []string
	for _, x := range ss {
		all = append(all, x.Op+":"+x.Status+":"+x.Error)
	}
	return strings.Join(all, ", ")
}

// T1: trust answer never acknowledged (fails); Try again; the new answer is
// acknowledged and taken; the run reports in. Does the helper get going and
// stay going, the question going to it?
func TestTryAgainAfterATrustAnswerNeverAcknowledgedThenWorks(t *testing.T) {
	const item = "dk-zr16tr01"
	e, h, q := r16TrustSetup(t, item)
	if err := e.s.Decide(item, Action{Kind: "ask-retry", To: q.ID}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 7; i++ {
		wake(e, "mac")
		revMacSync(t, e, &Acks{})
		tick(e)
	}
	e.s.helpTick(e.ctx)
	q = qByText(t, e, item, "What is this?")
	if err := e.s.Decide(item, Action{Kind: "ask-retry", To: q.ID}); err != nil {
		t.Fatalf("Try again: %v", err)
	}
	wake(e, "mac")
	r := revMacSync(t, e, &Acks{})
	var ids []string
	for _, x := range r.Starts {
		ids = append(ids, x.ID)
	}
	wake(e, "mac")
	revMacSync(t, e, &Acks{Starts: ids})
	for _, x := range r.Starts {
		if x.Op == "trust" {
			e.sendFrom(t, "mac", record.Record{Event: "session.trusted", Payload: json.RawMessage(`{"start_id":"` + x.ID + `","ok":true}`)})
		}
	}
	for i := 0; i < 3; i++ {
		e.s.helpTick(e.ctx)
	}
	f := onlyHelper(t, e, item)
	t.Logf("trusted: helper %s %q; starts %s", f.Status, f.Error, r16Starts(e, f.ID))
	if f.Status != store.HelpStarting {
		t.Errorf("FAILED after the trust answer went through: %s %q", f.Status, f.Error)
	}
	e.reportIn(t, f, "s-zr16tr01")
	for i := 0; i < 3; i++ {
		wake(e, "mac")
		revMacSync(t, e, &Acks{})
		tick(e)
		e.s.helpTick(e.ctx)
	}
	f = onlyHelper(t, e, item)
	q = qByText(t, e, item, "What is this?")
	t.Logf("reported in: helper %s %q run %s (was %s); question %s; starts %s", f.Status, f.Error, f.Run, h.Run, q.Status, r16Starts(e, f.ID))
	if f.Status != store.HelpRunning || q.Status == store.AskFailed {
		t.Errorf("not running: helper %s %q; question %s", f.Status, f.Error, q.Status)
	}
}

// T2: two Try agains in a row whose trust answers are both never
// acknowledged, then a third that's acknowledged. Each fails only for its
// own answer?
func TestTryAgainOnATrustAnswerThreeTimes(t *testing.T) {
	const item = "dk-zr16tr02"
	e, _, q := r16TrustSetup(t, item)
	for round := 1; round <= 2; round++ {
		if err := e.s.Decide(item, Action{Kind: "ask-retry", To: q.ID}); err != nil {
			t.Fatalf("round %d Try again: %v", round, err)
		}
		e.s.helpTick(e.ctx)
		if f := onlyHelper(t, e, item); f.Status != store.HelpStarting {
			t.Errorf("round %d: failed at once: %q; starts %s", round, f.Error, r16Starts(e, f.ID))
		}
		for i := 0; i < 7; i++ {
			wake(e, "mac")
			revMacSync(t, e, &Acks{})
			tick(e)
		}
		e.s.helpTick(e.ctx)
		f := onlyHelper(t, e, item)
		t.Logf("round %d: helper %s %q; starts %s", round, f.Status, f.Error, r16Starts(e, f.ID))
		if f.Status != store.HelpFailed || !strings.Contains(f.Error, "trust answer") {
			t.Errorf("round %d: helper %s %q", round, f.Status, f.Error)
		}
		q = qByText(t, e, item, "What is this?")
	}
	if err := e.s.Decide(item, Action{Kind: "ask-retry", To: q.ID}); err != nil {
		t.Fatalf("third Try again: %v", err)
	}
	e.s.helpTick(e.ctx)
	wake(e, "mac")
	r := revMacSync(t, e, &Acks{})
	e.s.helpTick(e.ctx)
	f := onlyHelper(t, e, item)
	t.Logf("third: helper %s %q; handed %d; starts %s", f.Status, f.Error, len(r.Starts), r16Starts(e, f.ID))
	if f.Status != store.HelpStarting || len(r.Starts) != 1 {
		t.Errorf("third Try again: helper %s %q handed %d", f.Status, f.Error, len(r.Starts))
	}
}

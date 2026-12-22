package server

// Review round 15: each test failed before its fix, or covers a rule no
// other test did.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// A helper's trust answer (Try again at the trust question, on a laptop)
// is never acknowledged: the helper fails, saying so. Try again then: does
// the new trust answer get a chance, or does the old expired one fail it
// again at once, every time?
func TestTryAgainAfterATrustAnswerNeverAcknowledged(t *testing.T) {
	ntfy, _ := fakeNtfy(t)
	e := newEnv(t, trustCfg(ntfy.URL))
	st := e.s.st
	e.captureStarts()
	st.LearnDir("mac", "/Users/c/app", "app", true)
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: "dk-zz15tr01", Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, "dk-zz15tr01", "What is this?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-zz15tr01")
	if h.Machine != "mac" {
		t.Fatalf("placed on %q", h.Machine)
	}
	starts, _ := st.Starts("mac", "pending")
	for _, s := range starts {
		st.StartSent(s.ID)
		st.StartResult(s.ID, true, "")
	}
	e.s.ApplyTrustBlocked("mac", map[string]string{h.Run: "/Users/c/app"})
	q := qByText(t, e, "dk-zz15tr01", "What is this?")
	if err := e.s.Decide("dk-zz15tr01", Action{Kind: "ask-retry", To: q.ID}); err != nil {
		t.Fatal(err)
	}
	// The trust answer's replies are all lost.
	for i := 0; i < 7; i++ {
		wake(e, "mac")
		revMacSync(t, e, &Acks{})
		tick(e)
	}
	e.s.helpTick(e.ctx)
	f := onlyHelper(t, e, "dk-zz15tr01")
	q = qByText(t, e, "dk-zz15tr01", "What is this?")
	t.Logf("after the lost replies: helper %s %q; question %s %q", f.Status, f.Error, q.Status, q.Error)
	if f.Status != store.HelpFailed || !strings.Contains(f.Error, "never confirmed") {
		t.Fatalf("setup: helper %+v", f)
	}
	// The laptop works again. Try again.
	if err := e.s.Decide("dk-zz15tr01", Action{Kind: "ask-retry", To: q.ID}); err != nil {
		t.Fatalf("Try again: %v", err)
	}
	f = onlyHelper(t, e, "dk-zz15tr01")
	t.Logf("after Try again: helper %s run %s (was %s)", f.Status, f.Run, h.Run)
	e.s.helpTick(e.ctx)
	f = onlyHelper(t, e, "dk-zz15tr01")
	q = qByText(t, e, "dk-zz15tr01", "What is this?")
	wake(e, "mac")
	r := revMacSync(t, e, &Acks{})
	ss, _ := st.StartsForIdea(f.ID)
	var all []string
	for _, x := range ss {
		all = append(all, x.Op+":"+x.Status+":"+x.Error)
	}
	t.Logf("a tick later: helper %s %q; question %s; handed %d starts; starts %v", f.Status, f.Error, q.Status, len(r.Starts), all)
	if f.Status != store.HelpStarting || len(r.Starts) != 1 {
		t.Errorf("Try again failed at once (helper %s, %q) and handed %d trust answers: the old expired answer fails every Try again", f.Status, f.Error, len(r.Starts))
	}
}

// A helper's start never acknowledged fails it; Try again starts a new run
// that the old expired start mustn't fail (guards st.Name == h.Run).
func TestTryAgainAfterAStartNeverAcknowledged(t *testing.T) {
	ntfy, _ := fakeNtfy(t)
	e := newEnv(t, trustCfg(ntfy.URL))
	st := e.s.st
	e.captureStarts()
	st.LearnDir("mac", "/Users/c/app", "app", true)
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: "dk-zz15st01", Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, "dk-zz15st01", "Why?", askNew)
	e.s.helpTick(e.ctx)
	for i := 0; i < 7; i++ {
		wake(e, "mac")
		revMacSync(t, e, &Acks{})
		tick(e)
	}
	e.s.helpTick(e.ctx)
	q := qByText(t, e, "dk-zz15st01", "Why?")
	if q.Status != store.AskFailed {
		t.Fatalf("setup: question %s", q.Status)
	}
	if err := e.s.Decide("dk-zz15st01", Action{Kind: "ask-retry", To: q.ID}); err != nil {
		t.Fatal(err)
	}
	e.s.helpTick(e.ctx)
	e.s.helpTick(e.ctx)
	wake(e, "mac")
	r := revMacSync(t, e, &Acks{})
	for _, x := range r.Starts { // the laptop stops the old run (gone already: that works)
		t.Logf("handed %s %s", x.Op, x.Name)
		if x.Op == "stop" {
			e.sendFrom(t, "mac", record.Record{Event: "session.stopped", Payload: json.RawMessage(`{"start_id":"` + x.ID + `","ok":true}`)})
		}
	}
	tick(e)
	for _, rn := range st.HelperRuns(onlyHelper(t, e, "dk-zz15st01").ID) {
		t.Logf("run %s %s", rn.Name, rn.State)
	}
	st.DB.Exec(`UPDATE helpers SET updated_at=updated_at-120`)
	e.s.helpTick(e.ctx)
	e.s.helpTick(e.ctx)
	wake(e, "mac")
	ids := []string{}
	for _, x := range r.Starts {
		ids = append(ids, x.ID)
	}
	r = revMacSync(t, e, &Acks{Starts: ids})
	for _, x := range r.Starts {
		t.Logf("then handed %s %s", x.Op, x.Name)
	}
	h := onlyHelper(t, e, "dk-zz15st01")
	q = qByText(t, e, "dk-zz15st01", "Why?")
	t.Logf("after Try again: helper %s run %s %q; question %s; handed %d", h.Status, h.Run, h.Error, q.Status, len(r.Starts))
	if h.Status != store.HelpStarting || len(r.Starts) != 1 {
		t.Errorf("Try again didn't start a new run")
	}
}

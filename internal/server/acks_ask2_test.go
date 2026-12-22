package server

// Review round 14 (the merge of main v0.10.4, and round 13's fixes): each
// test failed before its fix.

import (
	"testing"
	"time"

	"github.com/blobspire/docket/internal/store"
)

// r14Laptop sets up a helper running on the laptop "mac" (acknowledging syncs).
func r14Laptop(t *testing.T, item, sid string) (*env, store.Helper) {
	t.Helper()
	ntfy, _ := fakeNtfy(t)
	e := newEnv(t, trustCfg(ntfy.URL))
	st := e.s.st
	e.captureStarts()
	st.LearnDir("mac", "/Users/c/app", "app", true)
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: item, Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, item, "Why?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, item)
	if h.Machine != "mac" {
		t.Fatalf("placed on %q", h.Machine)
	}
	_, s1 := handed(revMacSync(t, e, &Acks{}))
	if len(s1) != 1 {
		t.Fatalf("start not handed: %v", s1)
	}
	tick(e)
	revMacSync(t, e, &Acks{Starts: s1})
	st.StartResult(s1[0], true, "")
	e.reportIn(t, h, sid)
	return e, onlyHelper(t, e, item)
}

// A helper's stop whose sync reply was lost; then a follow-up for it. FollowUp
// withdraws only a *pending* stop, so the re-handed stop goes out beside the
// follow-up.
func TestAStopWithdrawnForAFollowUpIsntHandedAgain(t *testing.T) {
	e, h := r14Laptop(t, "dk-zz14st01", "sid-zz14st01")
	st := e.s.st
	e.says(t, "mac", "sid-zz14st01", "dk-zz14st01", "Because.", nil)
	st.PatchSession("sid-zz14st01", store.SessionPatch{State: store.Str("idle"), LastEventAt: store.Int(time.Now().Add(-time.Hour).Unix())})
	ageAll(e, 3600)
	wake(e, "mac")
	e.s.helpTick(e.ctx)
	e.s.helpTick(e.ctx)
	run, _ := st.GetRun(h.Run)
	t.Logf("run %+v", run)
	r := revMacSync(t, e, &Acks{})
	var stopID string
	for _, s := range r.Starts {
		t.Logf("sync 1 starts: %+v", s)
		if s.Op == "stop" {
			stopID = s.ID
		}
	}
	if stopID == "" {
		t.Fatalf("no stop handed")
	}
	// That reply is lost. Cole asks a follow-up.
	tick(e)
	mustAsk(t, e, "dk-zz14st01", "And then?", h.ID)
	e.s.helpTick(e.ctx)
	run, _ = st.GetRun(h.Run)
	t.Logf("after follow-up: run state=%s", run.State)
	r = revMacSync(t, e, &Acks{})
	for _, d := range r.Deliveries {
		t.Logf("sync 2 delivery: %s %.60q", d.ID, d.Text)
	}
	for _, s := range r.Starts {
		t.Logf("sync 2 start: %s %s %v", s.Op, s.Name, s.Args)
		if s.ID == stopID {
			t.Errorf("the stop docket withdrew for the follow-up was handed out again beside it")
		}
	}
}

// A new agent's start whose sync reply was lost isn't handed out again once
// docket has moved on from that run (here: the agent failed meanwhile).
func TestAHelperStartMovedOnFromIsntHandedAgain(t *testing.T) {
	ntfy, _ := fakeNtfy(t)
	e := newEnv(t, trustCfg(ntfy.URL))
	st := e.s.st
	e.captureStarts()
	st.LearnDir("mac", "/Users/c/app", "app", true)
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: "dk-r14mv001", Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, "dk-r14mv001", "Why?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-r14mv001")
	if _, s1 := handed(revMacSync(t, e, &Acks{})); len(s1) != 1 {
		t.Fatalf("start not handed: %v", s1)
	}
	st.FailHelper(h, "given up")
	tick(e)
	if _, s2 := handed(revMacSync(t, e, &Acks{})); len(s2) != 0 {
		t.Errorf("handed again after docket moved on: %v", s2)
	}
}

package server

import (
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/store"
)

// Work called off isn't nudged to carry on after a usage limit, and isn't
// reported as stuck, while an ordinary session stopped the same way is.
func TestUsageLimitLeavesCalledOffWorkStopped(t *testing.T) {
	for _, nudges := range []int64{0, maxLimitNudges} {
		e := newEnv(t, "")
		st := e.s.st
		now := time.Now()
		hit, reset := now.Add(-3*time.Hour).Unix(), now.Add(-time.Hour).Unix()
		limited := func(id string, p store.SessionPatch) {
			p.Machine, p.State, p.HasPlugin, p.Cwd = store.Str("box"), store.Str("idle"), store.Bool(true), store.Str("/w/site")
			p.LimitHitAt, p.LimitResetsAt, p.LimitNudges = store.Int(hit), store.Int(reset), store.Int(nudges)
			if err := st.PatchSession(id, p); err != nil {
				t.Fatal(err)
			}
		}
		limited("sid-ordinary1", store.SessionPatch{})
		limited("sid-calledoff", store.SessionPatch{Idea: store.Str("idea-abcdefgh"), Run: store.Str("build-1")})
		// The build was called off: docket has a stop for its run.
		st.DB.Exec(`INSERT INTO helper_runs(name, helper_id, machine, state, created_at) VALUES ('build-1', 'idea-abcdefgh', 'box', 'stop', ?)`, now.Unix())
		if why := e.s.movedOn(sessionNow(t, st, "sid-calledoff")); why == "" {
			t.Fatal("setup: the build isn't called off")
		}
		e.s.watchLimits(now)
		ordinary, off := len(limitDeliveries(t, st, "sid-ordinary1")), len(limitDeliveries(t, st, "sid-calledoff"))
		_, ordinaryStuck := st.ActiveByKey("limit:sid-ordinary1")
		_, offStuck := st.ActiveByKey("limit:sid-calledoff")
		if nudges == 0 && (ordinary != 1 || off != 0) {
			t.Fatalf("nudges: ordinary %d, called off %d", ordinary, off)
		}
		if nudges > 0 && (!ordinaryStuck || offStuck) {
			t.Fatalf("stuck items: ordinary %v, called off %v", ordinaryStuck, offStuck)
		}
		for _, v := range e.s.LimitedSessions() {
			if v.Session.ID == "sid-calledoff" && !strings.Contains(v.Status, "called off") {
				t.Errorf("the Health page says: %q", v.Status)
			}
		}
	}
}

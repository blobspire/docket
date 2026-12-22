package server

import (
	"testing"
	"time"
)

// Built work, Build it chosen again, then closed or stashed inside the
// Undo window, then Reopen (which takes back your approval): no build.
func TestReopeningAPutAwayBuildAgain(t *testing.T) {
	for _, put := range []string{"done", "dismiss", "stash"} {
		t.Run(put, func(t *testing.T) {
			e, live, idea, item := shippedEmailBuild(t)
			e.s.hold = time.Hour
			for _, a := range []Action{{Kind: "choose", Option: 0}, {Kind: put}, {Kind: "reopen"}} {
				if err := e.s.Decide(item, a); err != nil {
					t.Fatal(a.Kind, err)
				}
			}
			it := mustItem(t, e, item)
			e.s.hold = 0
			settle(e)
			if l := liveSessions(live); len(l) != 0 {
				t.Errorf("%s then Reopen still built: item %s %q, idea %s, live %v", put, it.Status, it.Answer, mustIdea(t, e, idea).Status, l)
			}
		})
	}
}

// For comparison, first-time Build it (not built before): same sequence.
func TestReopeningAPutAwayFirstBuild(t *testing.T) {
	for _, put := range []string{"done", "dismiss", "stash"} {
		t.Run(put, func(t *testing.T) {
			e, live, idea, item := emailOpen(t)
			e.s.hold = time.Hour
			for _, a := range []Action{{Kind: "choose", Option: 0}, {Kind: put}, {Kind: "reopen"}} {
				if err := e.s.Decide(item, a); err != nil {
					t.Fatal(a.Kind, err)
				}
			}
			e.s.hold = 0
			settle(e)
			if l := liveSessions(live); len(l) != 0 {
				t.Errorf("%s then Reopen built: idea %s, live %v", put, mustIdea(t, e, idea).Status, l)
			}
		})
	}
}

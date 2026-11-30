package store

import (
	"testing"
	"time"
)

// A helper's life, step by step. Each step here is one transaction, so these
// are all the states docket can stop and start again in.

func newHelper(t *testing.T, s *Store, questions ...string) Helper {
	t.Helper()
	for i, q := range questions {
		var err error
		talk := Talk{ID: q, ItemID: "dk-helper01", Who: "you", Text: q}
		if i == 0 {
			err = s.AskNew(talk, "help-aaaaaaaa")
		} else {
			talk.Via = "help-aaaaaaaa"
			err = s.AskHelper(talk)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return theHelper(t, s)
}

func theHelper(t *testing.T, s *Store) Helper {
	t.Helper()
	h, ok, err := s.GetHelper("help-aaaaaaaa")
	if err != nil || !ok {
		t.Fatalf("no helper: %v", err)
	}
	return h
}

func question(t *testing.T, s *Store, id string) Talk {
	t.Helper()
	q, ok := s.GetTalk(id)
	if !ok {
		t.Fatalf("no question %s", id)
	}
	return q
}

func start(t *testing.T, s *Store, machine string, wantQuestions int) Helper {
	t.Helper()
	h, qs, ok, err := s.StartRun("help-aaaaaaaa", machine, "/w", "")
	if err != nil || !ok || len(qs) != wantQuestions {
		t.Fatalf("start on %s: ok %v, %d questions, %v", machine, ok, len(qs), err)
	}
	return h
}

func runState(t *testing.T, s *Store, name string) string {
	t.Helper()
	r, ok := s.GetRun(name)
	if !ok {
		return ""
	}
	return r.State
}

// Moving on: what the old session has is never given to the new one, what
// it hasn't got is, and the message that carried that is withdrawn.
func TestMovingOnNeverGivesAQuestionToTwoAgents(t *testing.T) {
	s := open(t)
	newHelper(t, s, "q1")
	h := start(t, s, "box", 1)
	if err := s.RunSeen(h.ID, "sid-1", "box", h.Run); err != nil {
		t.Fatal(err)
	}
	if err := s.AskHelper(Talk{ID: "q2", ItemID: "dk-helper01", Who: "you", Via: h.ID, Text: "q2"}); err != nil {
		t.Fatal(err)
	}
	h = theHelper(t, s)
	if !s.FollowUp(question(t, s, "q2"), h, Delivery{ID: "d2", ItemID: "dk-helper01", Machine: "box", SessionID: "sid-1", Nonce: "n2", Kind: "ask", Text: "q2"}) {
		t.Fatal("the follow-up wasn't sent")
	}
	if err := s.LeaveRun(h); err != nil {
		t.Fatal(err)
	}
	if q := question(t, s, "q1"); q.Status != AskFailed || !q.HadBy(h.Run) {
		t.Fatalf("q1, which the old session has: %+v", q)
	}
	if q := question(t, s, "q2"); q.Status != AskWaiting || q.Run != "" || q.DeliveryID != "" || q.Had != "" {
		t.Fatalf("q2, which it never got: %+v", q)
	}
	if d, _ := s.GetDelivery("d2"); d.Status != "dropped" {
		t.Fatalf("the old session can still get q2: its delivery is %s", d.Status)
	}
	if st := runState(t, s, h.Run); st != RunStop {
		t.Fatalf("the old run is %q", st)
	}
	next := start(t, s, "lab", 1)
	if next.Run == h.Run || question(t, s, "q1").Status != AskFailed || !question(t, s, "q2").HadBy(next.Run) {
		t.Fatalf("the new run %s has q1 (%+v), or not q2 (%+v)", next.Run, question(t, s, "q1"), question(t, s, "q2"))
	}

	// The old session can't take the helper back.
	if err := s.RunSeen(h.ID, "sid-late", "box", h.Run); err != nil {
		t.Fatal(err)
	}
	if now := theHelper(t, s); now.Run != next.Run || now.SessionID != "" || now.Status != HelpStarting {
		t.Fatalf("the old run took it back: %+v", now)
	}
	// Nor can a step decided before it moved on.
	if err := s.LeaveRun(h); err != nil {
		t.Fatal(err)
	}
	if s.FailHelper(h, "old news") || theHelper(t, s).Run != next.Run || runState(t, s, next.Run) != RunUp {
		t.Fatalf("a step for the old run changed the new one: %+v", theHelper(t, s))
	}
}

// A run starts only with something to ask, and only once.
func TestARunNeedsAQuestion(t *testing.T) {
	s := open(t)
	newHelper(t, s, "q1")
	s.FailQuestion("q1", "changed their mind")
	if h, _, ok, err := s.StartRun("help-aaaaaaaa", "box", "/w", ""); ok || err != nil {
		t.Fatalf("started with nothing to ask: %+v %v", h, err)
	}
	if h := theHelper(t, s); h.Status != HelpQueued || h.Run != "" || h.Runs != 0 || len(s.HelperRuns(h.ID)) != 0 {
		t.Fatalf("it changed: %+v", h)
	}
	if !s.RetryQuestion("q1") {
		t.Fatal("couldn't try again")
	}
	start(t, s, "box", 1)
	if _, _, ok, _ := s.StartRun("help-aaaaaaaa", "lab", "/w", ""); ok {
		t.Fatal("started twice")
	}
}

// A start that certainly didn't happen leaves nothing behind: nobody has its
// questions, and the next run gets them.
func TestAnUndoneStartLeavesNothing(t *testing.T) {
	s := open(t)
	newHelper(t, s, "q1", "q2")
	h := start(t, s, "box", 2)
	if err := s.UndoRun(h.Run, false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"q1", "q2"} {
		if q := question(t, s, id); q.Status != AskWaiting || q.Had != "" || q.Run != "" || q.SentAt != 0 {
			t.Fatalf("%s after the start was undone: %+v", id, q)
		}
	}
	if now := theHelper(t, s); now.Status != HelpQueued || now.Tries != 0 || runState(t, s, h.Run) != "" {
		t.Fatalf("after the start was undone: %+v", now)
	}
	next := start(t, s, "lab", 2)
	if err := s.UndoRun(next.Run, true); err != nil || theHelper(t, s).Tries != 1 {
		t.Fatalf("a counted try: %v %+v", err, theHelper(t, s))
	}
	// Once it has reported in, it did start.
	last := start(t, s, "box", 2)
	s.RunSeen(last.ID, "sid-1", "box", last.Run)
	if err := s.UndoRun(last.Run, false); err != nil || theHelper(t, s).Status != HelpRunning || !question(t, s, "q1").HadBy(last.Run) {
		t.Fatalf("a run that's up was undone: %v %+v", err, theHelper(t, s))
	}
}

// docket gave up on a session that then reports in: it carries on, with the
// questions it has, and no other starts.
func TestASessionThatReportsInLateCarriesOn(t *testing.T) {
	s := open(t)
	newHelper(t, s, "q1")
	h := start(t, s, "box", 1)
	if !s.FailHelper(h, "it never reported in") || question(t, s, "q1").Status != AskFailed {
		t.Fatalf("giving up: %+v", question(t, s, "q1"))
	}
	if err := s.RunSeen(h.ID, "sid-1", "box", h.Run); err != nil {
		t.Fatal(err)
	}
	now, q := theHelper(t, s), question(t, s, "q1")
	if now.Status != HelpRunning || now.SessionID != "sid-1" || q.Status != AskSent || q.Error != "" || q.GotAt == 0 {
		t.Fatalf("it reported in late: %+v %+v", now, q)
	}
	if _, _, ok, _ := s.StartRun(h.ID, "lab", "/w", ""); ok {
		t.Fatal("another started beside it")
	}
}

// A follow-up calls off a stop docket had planned; a finished one stands.
func TestAFollowUpKeepsItsRunUp(t *testing.T) {
	s := open(t)
	newHelper(t, s, "q1")
	h := start(t, s, "box", 1)
	s.RunSeen(h.ID, "sid-1", "box", h.Run)
	s.StopRun(h.Run, true)
	if st := runState(t, s, h.Run); st != RunStop {
		t.Fatalf("asked to stop, it's %q", st)
	}
	s.AskHelper(Talk{ID: "q2", ItemID: "dk-helper01", Who: "you", Via: h.ID, Text: "q2"})
	if !s.FollowUp(question(t, s, "q2"), theHelper(t, s), Delivery{ID: "d2", ItemID: "dk-helper01", Machine: "box", SessionID: "sid-1", Nonce: "n2", Kind: "ask", Text: "q2"}) {
		t.Fatal("the follow-up wasn't sent")
	}
	if st := runState(t, s, h.Run); st != RunUp || len(s.RunsToStop()) != 0 {
		t.Fatalf("asked something, it's still to be stopped: %q", st)
	}
	// The stop was already being tried: its result doesn't count any more.
	run, _ := s.GetRun(h.Run)
	s.StopTried(run, StopDone)
	if st := runState(t, s, h.Run); st != RunUp {
		t.Fatalf("a called-off stop still took effect: %q", st)
	}
}

// Try again hands a question out afresh, but remembers who had it, so their
// late answer still settles it. The sweep leaves nothing hanging.
func TestTryAgainRemembersWhoHadAQuestion(t *testing.T) {
	s := open(t)
	newHelper(t, s, "q1")
	h := start(t, s, "box", 1)
	s.RunSeen(h.ID, "sid-1", "box", h.Run)
	s.DB.Exec(`UPDATE talk SET sent_at=sent_at-90000, got_at=got_at-90000`)
	s.SweepQuestions(int64((24 * time.Hour).Seconds()), int64((7 * 24 * time.Hour).Seconds()))
	if q := question(t, s, "q1"); q.Status != AskFailed {
		t.Fatalf("after a day: %+v", q)
	}
	if !s.RetryQuestion("q1") || s.RetryQuestion("q1") {
		t.Fatal("try again works once")
	}
	q := question(t, s, "q1")
	if q.Status != AskWaiting || q.HadBy(h.Run) || !q.EverHadBy(h.Run) {
		t.Fatalf("tried again: %+v", q)
	}
}

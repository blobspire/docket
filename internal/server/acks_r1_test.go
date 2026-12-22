package server

import (
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/store"
)

const revMacCfg = `person = "Cole"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "mac"
mode = "push"
`

func revMacSync(t *testing.T, e *env, acks *Acks) SyncReply {
	t.Helper()
	reply, err := e.s.Receive("mac", strings.NewReader(`{"_cursor":"","_more":false}`+"\n"), nil, Hashes{Rules: "-", Context: "-", Acks: acks})
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

// REV-A1-1: a start whose reply was lost, after the idea's watchdog gave up on
// it ("took the session but never reported it started ... Try again") and
// Cole pressed Try again (or Dismiss): the old start is handed out again at
// the laptop's next sync, beside the new one.
func TestAcksRound1StaleStartRehandedAfterIdeaMovedOn(t *testing.T) {
	for _, act := range []string{"retry", "dismiss"} {
		t.Run(act, func(t *testing.T) {
			e := newEnv(t, revMacCfg)
			st := e.s.st
			e.captureStarts()
			st.EnsureProject("docket", "")
			st.LearnDir("mac", "/Users/c/code/docket", "docket", true)
			st.MachineSeen("mac")
			addIdea(t, e, "idea-rev00001", "docket", "research")
			e.s.placeIdeas(e.ctx)
			first := revMacSync(t, e, &Acks{})
			if len(first.Starts) != 1 {
				t.Fatalf("starts = %+v", first.Starts)
			}
			s1 := first.Starts[0].ID
			// The reply never arrives (laptop shut mid-sync), and the laptop
			// sleeps past laptopSilence.
			old := time.Now().Add(-laptopSilence - time.Minute).Unix()
			st.DB.Exec(`UPDATE starts SET sent_at=? WHERE id=?`, old, s1)
			st.EditIdea("idea-rev00001", func(x *store.Idea) error { x.StartedAt = old; return nil })
			e.s.watchIdeas(e.ctx)
			i, _, _ := st.GetIdea("idea-rev00001")
			if i.Status != store.IdeaFailed {
				t.Fatalf("idea %+v", i)
			}
			t.Logf("idea failed: %s", i.Error)
			if r := form(e, "/idea/idea-rev00001/"+act); r.Code != 200 {
				t.Fatalf("%s: %d %s", act, r.Code, r.Body)
			}
			e.s.placeIdeas(e.ctx)
			i, _, _ = st.GetIdea("idea-rev00001")
			t.Logf("after %s: idea status %s on %s (session name %s)", act, i.Status, i.Machine, i.SessionName)
			// The laptop wakes and syncs (new docket: it acknowledges, and has
			// nothing to acknowledge).
			next := revMacSync(t, e, &Acks{})
			var ids []string
			for _, s := range next.Starts {
				ids = append(ids, s.ID+"("+s.Op+" "+s.Name+")")
				if s.ID == s1 {
					t.Errorf("the stale start %s went out again after the idea was %s: %v", s1, act, ids)
				}
			}
			t.Logf("second sync handed starts %v", ids)
		})
	}
}

// REV-A1-2: an answer the laptop never acknowledged, dropped at the cap:
// the queue card still says it's on its way, and not stuck.
func TestAcksRound1NeverAckedAnswerCardSaysOnItsWay(t *testing.T) {
	e := newEnv(t, pushCfg)
	st := e.s.st
	st.PatchSession("s-lap", store.SessionPatch{Machine: store.Str("laptop"), State: store.Str("idle"), HasPlugin: store.Bool(true)})
	st.UpsertItem(store.Item{ID: "dk-rev00002", Kind: "ask", Title: "Which one", Project: "w", SessionID: "s-lap", Machine: "laptop", Source: "cli"})
	if err := e.s.Decide("dk-rev00002", Action{Kind: "answer", Text: "the second"}); err != nil {
		t.Fatal(err)
	}
	st.DB.Exec(`UPDATE deliveries SET hold_until=0`)
	n := 0
	for i := 0; i < 8; i++ {
		got, _ := handed(laptopSync(t, e, nil, false, &Acks{}))
		n += len(got)
		tick(e)
	}
	ds, _ := st.ItemDeliveries("dk-rev00002")
	it, _, _ := st.GetItem("dk-rev00002")
	t.Logf("handed %d times; item %s; delivery %s %q attempts %d", n, it.Status, ds[0].Status, ds[0].Error, ds[0].Attempts)
	v := itemView{Ranked: Ranked{Item: it}, Delivery: ds[0]}
	note, stuck := v.DeliveryNote()
	t.Logf("card: %q stuck=%v", note, stuck)
	if !stuck {
		t.Errorf("an answer docket gave up on (%s) shows %q, not stuck", ds[0].Error, note)
	}
}

// REV-A1-3: an answer whose reply was lost; Cole closes the item, a sync
// comes, Cole undoes the close. The answer is never handed out again, and
// can't be undone either ("already delivered").
func TestAcksRound1AnswerLostAfterCloseThenUndo(t *testing.T) {
	e := newEnv(t, pushCfg)
	st := e.s.st
	st.PatchSession("s-lap", store.SessionPatch{Machine: store.Str("laptop"), State: store.Str("idle"), HasPlugin: store.Bool(true)})
	st.UpsertItem(store.Item{ID: "dk-rev00003", Kind: "ask", Title: "Which one", Project: "w", SessionID: "s-lap", Machine: "laptop", Source: "cli"})
	if err := e.s.Decide("dk-rev00003", Action{Kind: "answer", Text: "the second"}); err != nil {
		t.Fatal(err)
	}
	st.DB.Exec(`UPDATE deliveries SET hold_until=0`)
	if got, _ := handed(laptopSync(t, e, nil, false, &Acks{})); len(got) != 1 {
		t.Fatalf("handed %v", got)
	}
	// Reply lost. Cole closes it (misclick), a sync comes, he undoes the close.
	if err := e.s.Decide("dk-rev00003", Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	tick(e)
	laptopSync(t, e, nil, false, &Acks{})
	if err := e.s.Decide("dk-rev00003", Action{Kind: "undo"}); err != nil {
		t.Fatal(err)
	}
	st.DB.Exec(`UPDATE deliveries SET hold_until=0`)
	it, _, _ := st.GetItem("dk-rev00003")
	tick(e)
	got, _ := handed(laptopSync(t, e, nil, false, &Acks{}))
	ds, _ := st.ItemDeliveries("dk-rev00003")
	var ack int
	st.DB.QueryRow(`SELECT ack_due FROM deliveries WHERE id=?`, ds[0].ID).Scan(&ack)
	t.Logf("item %s after undo; next sync handed %v; delivery %s ack_due=%d", it.Status, got, ds[0].Status, ack)
	if len(got) == 0 {
		t.Errorf("the answer the laptop never got isn't handed out again after the close was undone")
	}
	if err := e.s.Decide("dk-rev00003", Action{Kind: "undo"}); err != nil {
		t.Logf("undo of the answer: %v", err)
	}
}

// REV-A1-4: starts: 5 hands then expired with NeverAcked; and a late result
// for the expired start.
func TestAcksRound1StartCap(t *testing.T) {
	e := newEnv(t, pushCfg)
	st := e.s.st
	startFor(t, e, "start-cap", "idea-c")
	n := 0
	for i := 0; i < 10; i++ {
		_, got := handed(laptopSync(t, e, nil, false, &Acks{}))
		n += len(got)
		tick(e)
	}
	var status, why string
	var hands int
	st.DB.QueryRow(`SELECT status, error, hands FROM starts WHERE id='start-cap'`).Scan(&status, &why, &hands)
	t.Logf("handed %d; %s %q hands=%d", n, status, why, hands)
	if n != 5 || status != "expired" || why != store.NeverAcked {
		t.Errorf("cap: handed %d, %s %q", n, status, why)
	}
}

// REV-A1-5: a stop (PR #42) whose reply was lost, then Cole undoes the close:
// what the laptop gets next.
func TestAcksRound1StopRehandAfterUndo(t *testing.T) {
	e := newEnv(t, pushCfg)
	st := e.s.st
	st.PatchSession("s-lap", store.SessionPatch{Machine: store.Str("laptop"), State: store.Str("idle"), HasPlugin: store.Bool(true)})
	st.UpsertItem(store.Item{ID: "dk-rev00005", Kind: "human_task", Title: "Rotate the cert", Project: "w", SessionID: "s-lap", Machine: "laptop", Source: "cli"})
	if err := e.s.Decide("dk-rev00005", Action{Kind: "handoff"}); err != nil {
		t.Fatal(err)
	}
	st.DB.Exec(`UPDATE deliveries SET hold_until=0`)
	got, _ := handed(laptopSync(t, e, nil, false, &Acks{}))
	tick(e)
	laptopSync(t, e, nil, false, &Acks{Deliveries: got}) // the hand-off arrived
	if err := e.s.Decide("dk-rev00005", Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	st.DB.Exec(`UPDATE deliveries SET hold_until=0`)
	tick(e)
	stop, _ := handed(laptopSync(t, e, nil, false, &Acks{}))
	t.Logf("stop handed: %v", stop)
	// Lost. Cole undoes the close.
	if err := e.s.Decide("dk-rev00005", Action{Kind: "undo"}); err != nil {
		t.Fatal(err)
	}
	st.DB.Exec(`UPDATE deliveries SET hold_until=0`)
	tick(e)
	r := laptopSync(t, e, nil, false, &Acks{})
	for _, d := range r.Deliveries {
		t.Logf("next sync: %s %.90q", d.ID, d.Text)
	}
}

// REV-A1-3b: the same with a hand-off: its reply lost, Cole closes the task,
// a sync, then he undoes the close. The agent is told "carry on with it",
// but the hand-off itself never goes out again.
func TestAcksRound1HandOffLostAfterCloseThenUndo(t *testing.T) {
	e := newEnv(t, pushCfg)
	st := e.s.st
	st.PatchSession("s-lap", store.SessionPatch{Machine: store.Str("laptop"), State: store.Str("idle"), HasPlugin: store.Bool(true)})
	st.UpsertItem(store.Item{ID: "dk-rev00006", Kind: "human_task", Title: "Rotate the cert", Project: "w", SessionID: "s-lap", Machine: "laptop", Source: "cli"})
	if err := e.s.Decide("dk-rev00006", Action{Kind: "handoff"}); err != nil {
		t.Fatal(err)
	}
	st.DB.Exec(`UPDATE deliveries SET hold_until=0`)
	h, _ := handed(laptopSync(t, e, nil, false, &Acks{}))
	t.Logf("hand-off handed %v (reply lost)", h)
	if err := e.s.Decide("dk-rev00006", Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	st.DB.Exec(`UPDATE deliveries SET hold_until=0`)
	tick(e)
	r := laptopSync(t, e, nil, false, &Acks{})
	got, _ := handed(r)
	tick(e)
	laptopSync(t, e, nil, false, &Acks{Deliveries: got}) // this one arrived
	for _, d := range r.Deliveries {
		t.Logf("after close: %.80q", d.Text)
	}
	if err := e.s.Decide("dk-rev00006", Action{Kind: "undo"}); err != nil {
		t.Fatal(err)
	}
	st.DB.Exec(`UPDATE deliveries SET hold_until=0`)
	tick(e)
	r = laptopSync(t, e, nil, false, &Acks{})
	gotHandOff := false
	for _, d := range r.Deliveries {
		t.Logf("after undo: %s %.80q", d.ID, d.Text)
		gotHandOff = gotHandOff || d.ID == h[0]
	}
	if !gotHandOff {
		t.Errorf("the hand-off the laptop never got isn't handed out again, though the agent is told to carry on with it")
	}
}

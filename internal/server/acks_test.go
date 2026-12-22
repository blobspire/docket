package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
	"github.com/blobspire/docket/internal/ulid"
)

// laptopSync is one call of a laptop's sync: its records, whether more
// pages follow, and its acknowledgements (nil: an older docket).
func laptopSync(t *testing.T, e *env, recs []record.Record, more bool, acks *Acks) SyncReply {
	t.Helper()
	var b strings.Builder
	for _, r := range recs {
		if r.ID == "" {
			r.ID = ulid.Fresh(e.s.cfg.Now())
		}
		r.Machine = "laptop"
		line, _ := json.Marshal(r)
		b.Write(line)
		b.WriteByte('\n')
	}
	trailer, _ := json.Marshal(map[string]any{"_cursor": "", "_more": more})
	b.Write(trailer)
	b.WriteByte('\n')
	have := Hashes{Rules: "-", Context: "-", Acks: acks}
	reply, err := e.s.Receive("laptop", strings.NewReader(b.String()), nil, have)
	if err != nil {
		t.Fatal(err)
	}
	if reply.AcksOK != (acks != nil) {
		t.Fatalf("AcksOK = %v with acks %v", reply.AcksOK, acks)
	}
	return reply
}

func handed(reply SyncReply) (deliveries, starts []string) {
	for _, d := range reply.Deliveries {
		deliveries = append(deliveries, d.ID)
	}
	for _, s := range reply.Starts {
		starts = append(starts, s.ID)
	}
	return deliveries, starts
}

// laptopAnswer queues an answer for a running laptop session. Syncs a
// second apart: a delivery handed out in one call is looked at again in a
// later one.
func laptopAnswer(t *testing.T, e *env, id string) store.Delivery {
	t.Helper()
	st := e.s.st
	st.PatchSession("s-lap", store.SessionPatch{Machine: store.Str("laptop"), State: store.Str("idle"), HasPlugin: store.Bool(true)})
	d := store.Delivery{ID: id, ItemID: "dk-" + id, Machine: "laptop", SessionID: "s-lap", Nonce: "n" + id, Text: "the answer " + id, Kind: "answer"}
	if err := st.AddDelivery(d); err != nil {
		t.Fatal(err)
	}
	return d
}

func statusOfDelivery(e *env, id string) (status string, attempts int, why string) {
	e.s.st.DB.QueryRow(`SELECT status, attempts, error FROM deliveries WHERE id=?`, id).Scan(&status, &attempts, &why)
	return
}

func tick(e *env) {
	e.s.st.DB.Exec(`UPDATE deliveries SET sent_at=sent_at-2 WHERE sent_at>0`)
	e.s.st.DB.Exec(`UPDATE starts SET sent_at=sent_at-2 WHERE sent_at>0`)
}

// A sync reply lost on its way: the delivery it carried goes out again at
// the next sync, and stops going out once the laptop acknowledges it.
func TestLaptopGetsAgainWhatItNeverAcknowledged(t *testing.T) {
	e := newEnv(t, pushCfg)
	laptopAnswer(t, e, "d1")
	if got, _ := handed(laptopSync(t, e, nil, false, &Acks{})); len(got) != 1 {
		t.Fatalf("first sync handed %v", got)
	}
	tick(e)
	// The reply never arrived: nothing acknowledged.
	if got, _ := handed(laptopSync(t, e, nil, false, &Acks{})); len(got) != 1 || got[0] != "d1" {
		t.Fatalf("the next sync handed %v, want d1 again", got)
	}
	tick(e)
	if got, _ := handed(laptopSync(t, e, nil, false, &Acks{Deliveries: []string{"d1"}})); len(got) != 0 {
		t.Fatalf("acknowledged, then handed again: %v", got)
	}
	tick(e)
	if got, _ := handed(laptopSync(t, e, nil, false, &Acks{})); len(got) != 0 {
		t.Fatalf("acknowledged in an earlier sync, then handed again: %v", got)
	}
	if st, _, _ := statusOfDelivery(e, "d1"); st != "sent" {
		t.Fatalf("status %s", st)
	}
}

// What tells the server it arrived, besides an acknowledgement: the
// session's receipt in the same sync. And only a last page decides.
func TestLaptopReceiptAndPagesHoldTheRehand(t *testing.T) {
	e := newEnv(t, pushCfg)
	d := laptopAnswer(t, e, "d2")
	laptopSync(t, e, nil, false, &Acks{})
	tick(e)
	// A page with more to come: not yet.
	if got, _ := handed(laptopSync(t, e, nil, true, &Acks{})); len(got) != 0 {
		t.Fatalf("a page with more to come handed %v", got)
	}
	// The last page carries the receipt (the agent took it; the laptop
	// stopped before keeping its acknowledgement).
	rc := record.Record{Event: "docket.receipt", SessionID: "s-lap", Payload: json.RawMessage(`{"nonce":"` + d.Nonce + `"}`)}
	if got, _ := handed(laptopSync(t, e, []record.Record{rc}, false, &Acks{})); len(got) != 0 {
		t.Fatalf("handed %v though its receipt came in the same sync", got)
	}
}

// An older docket on the laptop sends no acknowledgements: a delivery goes
// out once, as before.
func TestOlderLaptopGetsADeliveryOnce(t *testing.T) {
	e := newEnv(t, pushCfg)
	laptopAnswer(t, e, "d3")
	laptopSync(t, e, nil, false, nil)
	tick(e)
	if got, _ := handed(laptopSync(t, e, nil, false, nil)); len(got) != 0 {
		t.Fatalf("an older laptop was handed %v again", got)
	}
	// Nor after it upgrades: it was handed out without an acknowledgement due.
	tick(e)
	if got, _ := handed(laptopSync(t, e, nil, false, &Acks{})); len(got) != 0 {
		t.Fatalf("after the upgrade, handed %v again", got)
	}
}

// A laptop that never acknowledges gets it a few times, then docket stops
// and says why. Another machine's acknowledgement counts for nothing.
func TestLaptopThatNeverAcknowledges(t *testing.T) {
	e := newEnv(t, pushCfg)
	laptopAnswer(t, e, "d4")
	e.s.st.Acked("box", []string{"d4"}, nil)
	n := 0
	for i := 0; i < 10; i++ {
		got, _ := handed(laptopSync(t, e, nil, false, &Acks{}))
		n += len(got)
		tick(e)
	}
	st, attempts, why := statusOfDelivery(e, "d4")
	if n != 5 || st != "dropped" || why != store.NeverAcked {
		t.Fatalf("handed %d times; now %s after %d (%q)", n, st, attempts, why)
	}
}

// startFor queues a start on the laptop for an idea waiting on it.
func startFor(t *testing.T, e *env, id, name string) {
	t.Helper()
	if err := e.s.st.AddIdea(store.Idea{ID: "idea-" + id, Project: "p", Title: "An idea", Status: store.IdeaStarting, Machine: "laptop", SessionName: name}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.st.AddStart(store.Start{ID: id, Machine: "laptop", Op: "start", Name: name, Cwd: "/x", IdeaID: "idea-" + id}); err != nil {
		t.Fatal(err)
	}
}

// Starts too: one never acknowledged goes out again, unless its result is
// in the sync; once acknowledged it doesn't.
func TestLaptopStartsAreHandedAgain(t *testing.T) {
	e := newEnv(t, pushCfg)
	startFor(t, e, "start-1", "idea-a")
	startFor(t, e, "start-2", "idea-b")
	if _, got := handed(laptopSync(t, e, nil, false, &Acks{})); len(got) != 2 {
		t.Fatalf("handed %v", got)
	}
	tick(e)
	res := record.Record{Event: "session.started", Payload: json.RawMessage(`{"start_id":"start-2","ok":true}`)}
	_, got := handed(laptopSync(t, e, []record.Record{res}, false, &Acks{}))
	if len(got) != 1 || got[0] != "start-1" {
		t.Fatalf("handed %v, want start-1 again (start-2's result came)", got)
	}
	tick(e)
	if _, got := handed(laptopSync(t, e, nil, false, &Acks{Starts: []string{"start-1"}})); len(got) != 0 {
		t.Fatalf("acknowledged, then handed %v", got)
	}
}

// An answer whose item was closed since it went out isn't handed out again.
func TestLaptopClosedItemsAnswerIsNotHandedAgain(t *testing.T) {
	e := newEnv(t, pushCfg)
	laptopAnswer(t, e, "d5")
	e.s.st.UpsertItem(store.Item{ID: "dk-d5", Kind: "human_task", Title: "x", Project: "w", SessionID: "s-lap", Machine: "laptop", Source: "cli"})
	laptopSync(t, e, nil, false, &Acks{})
	e.s.st.SetStatus("dk-d5", "done", "did it myself", "done")
	tick(e)
	if got, _ := handed(laptopSync(t, e, nil, false, &Acks{})); len(got) != 0 {
		t.Fatalf("handed %v again for a closed item", got)
	}
}

// A sync in pages hands an acknowledging laptop nothing until its last
// page, then what's handed again before anything newer (review round 1:
// a "marked done" handed again must not land after the "reopened" queued
// since). An older laptop still gets it page by page.
func TestLaptopGetsEverythingOnTheLastPageInOrder(t *testing.T) {
	e := newEnv(t, pushCfg)
	laptopAnswer(t, e, "d1")
	if got, _ := handed(laptopSync(t, e, nil, false, &Acks{})); len(got) != 1 {
		t.Fatalf("first sync handed %v", got)
	}
	tick(e) // that reply was lost
	laptopAnswer(t, e, "d2")
	if got, _ := handed(laptopSync(t, e, nil, true, &Acks{})); len(got) != 0 {
		t.Fatalf("a page before the last handed %v", got)
	}
	got, _ := handed(laptopSync(t, e, nil, false, &Acks{}))
	if strings.Join(got, ",") != "d1,d2" {
		t.Fatalf("last page handed %v, want d1 then d2", got)
	}
	laptopAnswer(t, e, "d3")
	if got, _ := handed(laptopSync(t, e, nil, true, nil)); len(got) != 1 {
		t.Fatalf("an older laptop's page handed %v", got)
	}
}

// A start docket gave up on (never acknowledged, 5 hands) fails its idea
// with that reason at the watchdog's next look, not hours later as a
// session that never reported in (review round 2).
func TestIdeaFailsWhenItsStartIsGivenUpOn(t *testing.T) {
	e := newEnv(t, pushCfg)
	st := e.s.st
	startFor(t, e, "start-cap2", "idea-cap2-1")
	st.EditIdea("idea-start-cap2", func(x *store.Idea) error { x.StartedAt = time.Now().Unix(); return nil })
	for i := 0; i < 6; i++ {
		laptopSync(t, e, nil, false, &Acks{})
		tick(e)
	}
	i, _, _ := st.GetIdea("idea-start-cap2")
	e.s.watchStart(context.Background(), i, time.Now().Add(20*time.Minute))
	if i, _, _ = st.GetIdea("idea-start-cap2"); i.Status != store.IdeaFailed || !strings.Contains(i.Error, "never confirmed") {
		t.Fatalf("idea %s: %q", i.Status, i.Error)
	}
}

// One handed out more than rehandWithin ago isn't handed out again: the
// laptop's mailbox may have forgotten it has it, and it would land twice
// (review round 2: an answer to an item reopened after a week).
func TestLaptopOldHandsArentHandedAgain(t *testing.T) {
	e := newEnv(t, pushCfg)
	laptopAnswer(t, e, "d9")
	if got, _ := handed(laptopSync(t, e, nil, false, &Acks{})); len(got) != 1 {
		t.Fatalf("first sync handed %v", got)
	}
	e.s.st.DB.Exec(`UPDATE deliveries SET sent_at=sent_at-7*24*3600 WHERE id='d9'`)
	if got, _ := handed(laptopSync(t, e, nil, false, &Acks{})); len(got) != 0 {
		t.Fatalf("a week later, handed %v again", got)
	}
}

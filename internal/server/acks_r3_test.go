package server

import (
	"testing"

	"github.com/blobspire/docket/internal/store"
)

func revA3Age(e *env, days float64) {
	e.s.st.DB.Exec(`UPDATE deliveries SET sent_at=sent_at-? WHERE sent_at>0`, int64(days*24*3600))
}

// Review a3: the reply carrying an answer is lost (laptop shut mid-sync),
// and the laptop's next complete sync is a week later (away). The laptop
// acknowledges nothing (it never got it): the answer should go out again,
// or at least be marked as not confirmed.
func TestAcksRound3LostReplyThenAWeekAway(t *testing.T) {
	e := newEnv(t, pushCfg)
	laptopAnswer(t, e, "d1")
	if got, _ := handed(laptopSync(t, e, nil, false, &Acks{})); len(got) != 1 {
		t.Fatalf("first sync handed %v", got)
	}
	revA3Age(e, 6.5) // reply lost; the laptop is back 6.5 days later
	got, _ := handed(laptopSync(t, e, nil, false, &Acks{}))
	status, attempts, why := statusOfDelivery(e, "d1")
	var ackDue int
	e.s.st.DB.QueryRow(`SELECT ack_due FROM deliveries WHERE id='d1'`).Scan(&ackDue)
	t.Logf("after the week: handed %v; d1 status=%s attempts=%d ack_due=%d error=%q", got, status, attempts, ackDue, why)
	if len(got) == 0 && status == "sent" && why == "" {
		t.Errorf("the answer the laptop never got is left as sent, with no error: lost silently")
	}
}

// Review a3: answer handed, reply lost, Cole closes the item (the answer
// waits while it's closed), and undoes the close 6+ days later. The laptop
// never got it and synced (acknowledging nothing) all along.
func TestAcksRound3ClosedThenReopenedAfterSixDays(t *testing.T) {
	e := newEnv(t, pushCfg)
	laptopAnswer(t, e, "d5")
	e.s.st.UpsertItem(store.Item{ID: "dk-d5", Kind: "human_task", Title: "x", Project: "w", SessionID: "s-lap", Machine: "laptop", Source: "cli"})
	laptopSync(t, e, nil, false, &Acks{}) // reply lost
	e.s.st.SetStatus("dk-d5", "done", "did it myself", "done")
	for day := 0; day < 7; day++ {
		revA3Age(e, 1)
		if got, _ := handed(laptopSync(t, e, nil, false, &Acks{})); len(got) != 0 {
			t.Fatalf("day %d: handed %v for a closed item", day, got)
		}
	}
	e.s.st.SetStatus("dk-d5", "open", "", "reopened")
	revA3Age(e, 0.001)
	got, _ := handed(laptopSync(t, e, nil, false, &Acks{}))
	status, attempts, why := statusOfDelivery(e, "d5")
	t.Logf("after the reopen: handed %v; d5 status=%s attempts=%d error=%q", got, status, attempts, why)
	if len(got) == 0 {
		t.Errorf("reopened after 7 days: the answer the laptop never got isn't handed out (status %s, error %q)", status, why)
	}
}

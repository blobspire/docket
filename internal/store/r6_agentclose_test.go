package store

// Review round 6: store.AgentClose against the code it replaced (ingest's
// read-then-write: SetAgentClose / SetStatus+WithdrawAnswers), for every
// item status, closing-decision history, note and pending delivery.

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// The old ingest code, inlined (from edeb31a internal/ingest/ingest.go).
func r6OldClip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

func r6Active(status string) bool {
	return status == "maybe" || status == "open" || status == "snoozed" || status == "answered"
}

func r6HumanClosed(action, prev string) bool {
	switch action {
	case "done", "dismiss", "noise", "unstash":
		return true
	case "stash":
		return prev == "open" || prev == "snoozed" || prev == "maybe"
	}
	return false
}

func r6OldAgentClose(s *Store, id, note string, answers bool) error {
	it, _, err := s.GetItem(id)
	if err != nil {
		return err
	}
	if it.Status == "done" || it.Status == "dismissed" {
		if act, prev := s.ClosingDecision(it.ID); !answers && r6HumanClosed(act, prev) {
			return s.SetAgentClose(it.ID, r6OldClip(strings.TrimSpace(note), 2000))
		}
		return nil
	}
	if !(r6Active(it.Status) || it.Status == "delivered") {
		return nil
	}
	res := note
	if res == "" {
		res = "resolved by the agent"
	}
	if err := s.SetStatus(it.ID, "done", res, ""); err != nil {
		return err
	}
	return s.WithdrawAnswers(it.ID, 0, "the agent closed the item before it went out")
}

type r6Dec struct{ action, prev string }

func r6Setup(t *testing.T, s *Store, status string, hist []r6Dec, pending bool, agentNote string) {
	t.Helper()
	id := "dk-r6eq"
	if _, _, err := s.UpsertItem(Item{ID: id, Kind: "human_task", Title: "x", Project: "w", SessionID: "s", Machine: "m", Source: "cli", DedupeKey: "key:w/x"}); err != nil {
		t.Fatal(err)
	}
	ts := int64(1000)
	for _, d := range hist {
		s.DB.Exec(`INSERT INTO decisions(item_id, ts, action, answer, prev_status) VALUES (?,?,?,?,?)`, id, ts, d.action, "", d.prev)
		ts++
	}
	snooze := any(nil)
	if status == "snoozed" {
		snooze = int64(9999999999)
	}
	resAt := any(nil)
	if closedStatus(status) {
		resAt = int64(2000)
	}
	s.DB.Exec(`UPDATE items SET status=?, snoozed_until=?, resolved_at=?, resolution=?, agent_note=?, agent_closed_at=? WHERE id=?`,
		status, snooze, resAt, map[bool]string{true: "human res", false: ""}[closedStatus(status)], agentNote, map[bool]int64{true: 1500, false: 0}[agentNote != ""], id)
	if pending {
		s.AddDelivery(Delivery{ID: "d1", ItemID: id, Machine: "m", SessionID: "s", Text: "answer " + AnswerMark + " go", Nonce: "n1", Kind: "answer"})
		s.AddDelivery(Delivery{ID: "d2", ItemID: id, Machine: "m", SessionID: "s", Text: "live", Nonce: "n2", Kind: "answer", LiveOnly: true})
		s.AddDelivery(Delivery{ID: "d3", ItemID: id, Machine: "m", SessionID: "s", Text: "note", Nonce: "n3", Kind: "note"})
		s.AddDelivery(Delivery{ID: "d4", ItemID: id, Machine: "m", SessionID: "s", Text: "x " + AnswerMark + " y", Nonce: "n4", Kind: ""})
	}
}

func r6Snap(s *Store) string {
	var b strings.Builder
	var st, res, an string
	var snz, resAt, aca, upd int64
	s.DB.QueryRow(`SELECT status, resolution, agent_note, COALESCE(snoozed_until,0), COALESCE(resolved_at,0), agent_closed_at, updated_at FROM items WHERE id='dk-r6eq'`).Scan(&st, &res, &an, &snz, &resAt, &aca, &upd)
	// times: only "set by the call" vs the fixture's value.
	norm := func(v int64) string {
		switch {
		case v == 0:
			return "0"
		case v < 1e9 || v == 9999999999:
			return fmt.Sprint(v)
		}
		return "now"
	}
	fmt.Fprintf(&b, "item status=%s res=%q note=%q(len %d) snoozed=%s resolved=%s agentAt=%s\n", st, trunc(res), trunc(an), len(an), norm(snz), norm(resAt), norm(aca))
	rows, _ := s.DB.Query(`SELECT id, status, error, withdrawn_by FROM deliveries ORDER BY id`)
	for rows.Next() {
		var id, st, e string
		var wb int64
		rows.Scan(&id, &st, &e, &wb)
		fmt.Fprintf(&b, "  %s %s %q %d\n", id, st, e, wb)
	}
	rows.Close()
	var nd int
	s.DB.QueryRow(`SELECT COUNT(*) FROM decisions`).Scan(&nd)
	fmt.Fprintf(&b, "decisions=%d\n", nd)
	return b.String()
}

func trunc(s string) string {
	if len(s) > 40 {
		return s[:20] + "..." + s[len(s)-10:]
	}
	return s
}

func TestRound6AgentCloseMatchesOld(t *testing.T) {
	if os.Getenv("R6_FULL") == "" && os.Getenv("KT_N") == "" { // run.sh passes only KT_N
		t.Skip("4608 cases, ~9 minutes: set KT_N=1 (run.sh) or R6_FULL=1")
	}
	statuses := []string{"maybe", "open", "snoozed", "answered", "delivered", "done", "dismissed", "expired", "logged"}
	hists := [][]r6Dec{
		nil,
		{{"done", "open"}},
		{{"dismiss", "open"}},
		{{"noise", "open"}},
		{{"unstash", "delivered"}},
		{{"stash", "open"}},
		{{"stash", "delivered"}},
		{{"stash", "maybe"}},
		{{"stash", "snoozed"}},
		{{"expire", "open"}},
		{{"done", "delivered"}, {"stash", "done"}},
		{{"done", "delivered"}, {"reclassify", "done"}},
		{{"handoff", "open"}},
		{{"answer", "open"}},
		{{"done", "open"}, {"unstash", "done"}},
		{{"reopen", "done"}},
	}
	long := strings.Repeat("é", 1500) // 3000 bytes, 1500 runes
	longASCII := strings.Repeat("a", 2500)
	notes := []string{"", "  did it  ", long, longASCII}
	diffs := 0
	n := 0
	for _, status := range statuses {
		for hi, h := range hists {
			for _, pending := range []bool{false, true} {
				for _, prior := range []string{"", "first note"} {
					for ni, note := range notes {
						for _, answers := range []bool{false, true} {
							n++
							a, b := open(t), open(t)
							r6Setup(t, a, status, h, pending, prior)
							r6Setup(t, b, status, h, pending, prior)
							errA := r6OldAgentClose(a, "dk-r6eq", note, answers)
							errB := b.AgentClose("dk-r6eq", note, r6OldClip(strings.TrimSpace(note), 2000), func(action, prev string) bool { return !answers && r6HumanClosed(action, prev) })
							sa, sb := r6Snap(a), r6Snap(b)
							if sa != sb || (errA == nil) != (errB == nil) {
								diffs++
								if diffs <= 12 {
									t.Errorf("status=%s hist#%d pending=%v prior=%q note#%d answers=%v:\nold (err %v):\n%snew (err %v):\n%s", status, hi, pending, prior, ni, answers, errA, sa, errB, sb)
								}
							}
						}
					}
				}
			}
		}
	}
	t.Logf("%d cases, %d differ", n, diffs)
}

// A missing item: the old code (GetItem ok=false) returned nil after lookup;
// AgentClose on a vanished id returns sql.ErrNoRows.
func TestRound6AgentCloseMissingItem(t *testing.T) {
	s := open(t)
	err := s.AgentClose("dk-nope", "x", "x", func(string, string) bool { return true })
	t.Logf("AgentClose on a missing id: %v", err)
}

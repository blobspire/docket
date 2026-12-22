package server

// Review round 15: each test failed before its fix, or covers a rule no
// other test did.

import (
	"testing"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// A helper asked about the human's own item (no session filed it) closes it
// after you did, from a shell its session id didn't reach (no DOCKET_SESSION
// nor CLAUDE_CODE_SESSION_ID: sid ""). It isn't the item's own agent: Undo
// should reopen it, as round 13 made it and round 14's tests say.
func TestAHelperWithoutASessionIDClosesYourItem(t *testing.T) {
	for _, sid := range []string{"sid-zz15cl1", ""} {
		t.Run("sid="+sid, func(t *testing.T) {
			e := newEnv(t, askCfg)
			st := e.s.st
			e.captureStarts()
			st.SetDir("box", "/srv/site", "site")
			st.UpsertItem(store.Item{ID: "dk-zz15cl01", Kind: "issue", Source: "cli", Title: "Site is down", Project: "site"})
			mustAsk(t, e, "dk-zz15cl01", "Restart it?", askNew)
			e.s.helpTick(e.ctx)
			h := onlyHelper(t, e, "dk-zz15cl01")
			e.reportIn(t, h, "sid-zz15cl1")
			env := map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run}
			e.says(t, "box", "sid-zz15cl1", "dk-zz15cl01", "Restarted.", nil)
			q := qByText(t, e, "dk-zz15cl01", "Restart it?")
			t.Logf("question %s; helper %s on %s", q.Status, h.Machine, h.Run)
			if err := e.s.Decide("dk-zz15cl01", Action{Kind: "done"}); err != nil {
				t.Fatal(err)
			}
			e.send(t, record.Record{Event: "cli.done", SessionID: sid, Env: env, Done: &record.Done{ItemID: "dk-zz15cl01"}}, ingest.Options{HelperClosed: e.s.helperClosed})
			it := mustItem(t, e, "dk-zz15cl01")
			rows, _ := st.DB.Query(`SELECT event, processed, '' FROM events ORDER BY rowid DESC LIMIT 2`)
			for rows.Next() {
				var ev, er string
				var pr int
				rows.Scan(&ev, &pr, &er)
				t.Logf("event %s processed=%d err=%q", ev, pr, er)
			}
			rows.Close()
			ds, _ := st.DB.Query(`SELECT action, prev_status FROM decisions WHERE item_id='dk-zz15cl01' ORDER BY id`)
			for ds.Next() {
				var a, p string
				ds.Scan(&a, &p)
				t.Logf("decision %s prev=%s", a, p)
			}
			ds.Close()
			t.Logf("after its done: status=%s agent_closed_at=%d closed_by=%q", it.Status, it.AgentClosedAt, st.Get(store.ClosedBy+"dk-zz15cl01"))
			if err := e.s.Decide("dk-zz15cl01", Action{Kind: "undo"}); err != nil {
				t.Fatal(err)
			}
			it = mustItem(t, e, "dk-zz15cl01")
			t.Logf("after Undo: status=%s", it.Status)
			if it.Status != "open" {
				t.Errorf("a helper's close beside yours on another's item was kept: Undo left it %s", it.Status)
			}
		})
	}
}

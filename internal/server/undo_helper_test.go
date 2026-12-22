package server

import (
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// Review round 13: a helper (an agent docket started to answer a question) runs
// docket done <id> with no note after the human's Done, before its "marked
// done" went out; the human then Undoes their Done. main's UndoAuto leaves
// the item closed "by the agent" unless the helper's close is set aside:
// it is, and Undo reopens it (nothing is left to tell the filing agent).
func TestAHelperCloseBesideYoursUndone(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	st.PatchSession("s-filer0hc", store.SessionPatch{Machine: store.Str("box"), State: store.Str("busy"), HasPlugin: store.Bool(true)})
	e.file(t, "s-filer0hc", record.Item{ID: "dk-hlpcls01", Kind: "human_task", Blocking: true, Title: "Plug in the robot", Project: "site"})
	mustAsk(t, e, "dk-hlpcls01", "Is it plugged in?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-hlpcls01")
	e.reportIn(t, h, "sid-hlpcls1")

	if err := e.s.Decide("dk-hlpcls01", Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	ds, _ := st.ItemDeliveries("dk-hlpcls01")
	for _, d := range ds {
		t.Logf("after Done: %s kind=%s to=%s status=%s %q", d.ID, d.Kind, d.SessionID, d.Status, d.Text)
	}
	// The helper says it's done (no note).
	e.send(t, record.Record{Event: "cli.done", SessionID: "sid-hlpcls1", Env: map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run}, Done: &record.Done{ItemID: "dk-hlpcls01"}}, ingest.Options{HelperClosed: e.s.helperClosed})
	it := mustItem(t, e, "dk-hlpcls01")
	t.Logf("after helper done: status=%s agent_closed_at=%d", it.Status, it.AgentClosedAt)
	// Closed by you already: the helper didn't close it, and nobody's told it did.
	if by := st.Get(store.ClosedBy + "dk-hlpcls01"); by != "" || it.AgentClosedAt != 0 {
		t.Errorf("closed by %q, agent_closed_at %d", by, it.AgentClosedAt)
	}
	ds, _ = st.ItemDeliveries("dk-hlpcls01")
	for _, d := range ds {
		if d.SessionID == "s-filer0hc" && d.Kind == "note" {
			t.Errorf("the filing agent was told %q", d.Text)
		}
	}
	if err := e.s.Decide("dk-hlpcls01", Action{Kind: "undo"}); err != nil {
		t.Fatal(err)
	}
	it = mustItem(t, e, "dk-hlpcls01")
	ds, _ = st.ItemDeliveries("dk-hlpcls01")
	told := false
	for _, d := range ds {
		t.Logf("after Undo: %s kind=%s to=%s status=%s %q", d.ID, d.Kind, d.SessionID, d.Status, d.Text)
		if d.SessionID == "s-filer0hc" && d.Kind != "ask" && d.Status != "dropped" {
			told = true
		}
	}
	t.Logf("after Undo: status=%s resolution=%q closedBy=%q", it.Status, it.Resolution, st.Get(store.ClosedBy+"dk-hlpcls01"))
	if it.Status != "open" {
		t.Errorf("item is %s after Undo (told the filing agent: %v)", it.Status, told)
	}
}

// Review round 13: after that, Reopen tells the filing agent it closed the item itself.
func TestAHelperCloseBesideYoursUndoneThenReopened(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	st.PatchSession("s-filer0hc", store.SessionPatch{Machine: store.Str("box"), State: store.Str("busy"), HasPlugin: store.Bool(true)})
	e.file(t, "s-filer0hc", record.Item{ID: "dk-hlpcls02", Kind: "issue", Title: "Site is down", Project: "site"})
	mustAsk(t, e, "dk-hlpcls02", "Restart it?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-hlpcls02")
	e.reportIn(t, h, "sid-hlpcls2")
	if err := e.s.Decide("dk-hlpcls02", Action{Kind: "dismiss"}); err != nil {
		t.Fatal(err)
	}
	e.send(t, record.Record{Event: "cli.done", SessionID: "sid-hlpcls2", Env: map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run}, Done: &record.Done{ItemID: "dk-hlpcls02"}}, ingest.Options{HelperClosed: e.s.helperClosed})
	if err := e.s.Decide("dk-hlpcls02", Action{Kind: "undo"}); err != nil {
		t.Fatal(err)
	}
	// Undo reopens it (the helper's close beside yours isn't kept); were it
	// closed, Reopen mustn't tell the filing agent it closed it.
	if it := mustItem(t, e, "dk-hlpcls02"); it.Status != "open" {
		if err := e.s.Decide("dk-hlpcls02", Action{Kind: "reopen"}); err != nil {
			t.Fatal(err)
		}
	}
	ds, _ := st.ItemDeliveries("dk-hlpcls02")
	for _, d := range ds {
		t.Logf("%s kind=%s to=%s status=%s %q", d.ID, d.Kind, d.SessionID, d.Status, d.Text)
		if d.SessionID == "s-filer0hc" && d.Kind == "note" && strings.Contains(d.Text, "which you closed") {
			t.Errorf("the filing agent is told it closed the item; a helper did")
		}
	}
}

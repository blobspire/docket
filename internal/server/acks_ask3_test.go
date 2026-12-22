package server

// Review round 14 (the merge of main v0.10.4, and round 13's fixes): each
// test failed before its fix.

import (
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// A helper's start a laptop never acknowledges: given up on after 5 hands.
// What happens to the helper and its question, over a few rounds?
func TestAHelperStartALaptopNeverAcknowledgesFails(t *testing.T) {
	ntfy, _ := fakeNtfy(t)
	e := newEnv(t, trustCfg(ntfy.URL))
	st := e.s.st
	e.captureStarts()
	st.LearnDir("mac", "/Users/c/app", "app", true)
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: "dk-zz14na01", Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, "dk-zz14na01", "Why?", askNew)
	total := 0
	for round := 0; round < 4; round++ {
		e.s.helpTick(e.ctx)
		for i := 0; i < 6; i++ {
			wake(e, "mac")
			_, s := handed(revMacSync(t, e, &Acks{}))
			total += len(s)
			tick(e)
		}
		e.s.helpTick(e.ctx)
		hs, _ := st.HelpersOn("dk-zz14na01")
		q := qByText(t, e, "dk-zz14na01", "Why?")
		starts, _ := st.StartsForIdea(hs[0].ID)
		ss := []string{}
		for _, x := range starts {
			ss = append(ss, x.Status+":"+x.Error)
		}
		t.Logf("round %d: helper %s tries=%d run=%q; question %s %q; starts %v", round, hs[0].Status, hs[0].Tries, hs[0].Run, q.Status, q.Error, ss)
	}
	t.Logf("handed %d starts in all", total)
	if q := qByText(t, e, "dk-zz14na01", "Why?"); q.Status != store.AskFailed {
		t.Errorf("after 4 rounds of 5 unacknowledged hands, the question is %s: nobody is told the laptop never confirms", q.Status)
	}
}

// A follow-up to a helper on a laptop that never acknowledges its delivery.
func TestAHelperFollowUpALaptopNeverAcknowledgesFails(t *testing.T) {
	e, h := r14Laptop(t, "dk-zz14fu01", "sid-zz14fu01")
	st := e.s.st
	e.says(t, "mac", "sid-zz14fu01", "dk-zz14fu01", "Because.", nil)
	mustAsk(t, e, "dk-zz14fu01", "And then?", h.ID)
	e.s.helpTick(e.ctx)
	n := 0
	for i := 0; i < 8; i++ {
		wake(e, "mac")
		d, _ := handed(revMacSync(t, e, &Acks{}))
		n += len(d)
		tick(e)
		e.s.helpTick(e.ctx)
	}
	q := qByText(t, e, "dk-zz14fu01", "And then?")
	d, _ := st.GetDelivery(q.DeliveryID)
	t.Logf("handed %d; question %s %q; delivery %s %q", n, q.Status, q.Error, d.Status, d.Error)
	if q.Status != store.AskFailed {
		t.Errorf("the follow-up is %s with its delivery %s", q.Status, d.Status)
	}
}

// Round 13's fix: a helper's close beside yours isn't kept. A helper that
// filed the item itself (it's the item's own agent) closing it after you:
// is it kept beside (main's rule for an item's own agent)?
func TestAHelpersCloseOfItsOwnItemBesideYours(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	st.PatchSession("s-filer0zz", store.SessionPatch{Machine: store.Str("box"), State: store.Str("busy"), HasPlugin: store.Bool(true)})
	e.file(t, "s-filer0zz", record.Item{ID: "dk-zz14ow01", Kind: "issue", Title: "Site is down", Project: "site"})
	mustAsk(t, e, "dk-zz14ow01", "Restart it?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-zz14ow01")
	e.reportIn(t, h, "sid-zz14ow1")
	env := map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run}
	// The helper files its own item.
	it := record.Item{ID: "dk-zz14ow02", Kind: "human_task", Title: "Renew the cert", Project: "site"}
	e.send(t, record.Record{Event: "cli.file", SessionID: "sid-zz14ow1", Env: env, Item: &it}, ingest.Options{HelperClosed: e.s.helperClosed})
	own := mustItem(t, e, "dk-zz14ow02")
	t.Logf("filed: session=%s status=%s", own.SessionID, own.Status)
	if err := e.s.Decide("dk-zz14ow02", Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	e.send(t, record.Record{Event: "cli.done", SessionID: "sid-zz14ow1", Env: env, Done: &record.Done{ItemID: "dk-zz14ow02"}}, ingest.Options{HelperClosed: e.s.helperClosed})
	own = mustItem(t, e, "dk-zz14ow02")
	t.Logf("after its done: status=%s agent_closed_at=%d", own.Status, own.AgentClosedAt)
	if err := e.s.Decide("dk-zz14ow02", Action{Kind: "undo"}); err != nil {
		t.Fatal(err)
	}
	own = mustItem(t, e, "dk-zz14ow02")
	t.Logf("after Undo: status=%s resolution=%q", own.Status, own.Resolution)
	if own.Status == "open" {
		t.Errorf("its own agent said done beside your Done; Undo reopened it (main keeps the agent's close)")
	}
}

// Two identical saves (same save_id) at once.
func TestTheSameSaveManyAtOnceIsKeptOnce(t *testing.T) {
	e := ideasEnv(t, "")
	id := "dict-zz14conc"
	if err := e.s.st.AddDictation(store.Dictation{ID: id, Source: "voice", Status: store.DictDraft, Text: "SAID"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape("SAID MORE"), "came", url.QueryEscape("SAID"), "save_id", "s1")
		}()
	}
	wg.Wait()
	d, _, _ := e.s.st.GetDictation(id)
	if n := strings.Count(d.Text, "MORE"); n != 1 {
		t.Errorf("kept %d times: %q", n, d.Text)
	}
	_ = time.Now
}

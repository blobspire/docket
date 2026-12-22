package server

// What a stashed item's sheet says once its agent closed it (review round 2
// of PR #42).

import (
	"regexp"
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
)

var stateBanner = regexp.MustCompile(`(?s)<div class="banner[^"]*" data-part="state">.*?</div></div>`)
var tags = regexp.MustCompile(`<[^>]+>`)

func bannerOf(t *testing.T, e *env, id string) string {
	t.Helper()
	body := getOK(t, e, "/item/"+id)
	m := stateBanner.FindString(body)
	return strings.Join(strings.Fields(tags.ReplaceAllString(m, " ")), " ")
}

// A stashed item its agent closed without a note: does the sheet show the close?
func TestStashedSheetAgentCloseWithoutNote(t *testing.T) {
	e := newEnv(t, "")
	e.file(t, "s", record.Item{ID: "dk-sn000001", Kind: "ask", Title: "which GPU?", Project: "w", Options: []string{"A100", "H100"}})
	e.s.Decide("dk-sn000001", Action{Kind: "choose", Option: 0})
	confirmAnswer(t, e, "dk-sn000001")
	e.s.Decide("dk-sn000001", Action{Kind: "stash"})
	before := bannerOf(t, e, "dk-sn000001")
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: "dk-sn000001"}}, ingest.Options{})
	it, _, _ := e.s.st.GetItem("dk-sn000001")
	after := bannerOf(t, e, "dk-sn000001")
	t.Logf("status %s, resolution %q, last action %q", it.Status, it.Resolution, e.s.st.LastDecision(it.ID))
	t.Logf("before the agent's close: %s", before)
	t.Logf("after the agent's close:  %s", after)
	if before == after || !strings.Contains(after, "agent") {
		t.Errorf("the stashed sheet reads the same once the agent closed it (no note): %q", after)
	}
}

// Same, but the answer was still on its way when the agent closed.
func TestStashedSheetAgentCloseBeforeItWentOut(t *testing.T) {
	e := newEnv(t, "")
	e.file(t, "s", record.Item{ID: "dk-sn000002", Kind: "ask", Title: "which GPU?", Project: "w", Options: []string{"A100", "H100"}})
	e.s.Decide("dk-sn000002", Action{Kind: "choose", Option: 0})
	e.s.Decide("dk-sn000002", Action{Kind: "stash"})
	e.send(t, record.Record{Event: "cli.done", SessionID: "s", Done: &record.Done{ItemID: "dk-sn000002"}}, ingest.Options{})
	after := bannerOf(t, e, "dk-sn000002")
	t.Logf("after: %s", after)
	if !strings.Contains(after, "agent") {
		t.Errorf("the stashed sheet doesn't say the agent closed it: %q", after)
	}
}

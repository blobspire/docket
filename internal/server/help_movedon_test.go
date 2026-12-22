package server

import (
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/store"
)

// A message to a session docket has since moved on from (a new agent it
// left) isn't delivered, and the agent that sent it is told.
func TestAMessageToAnAgentDocketMovedOnFromTellsItsSender(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", t.TempDir(), "site")
	h := siteHelper(t, e, "dk-movmsg01", "sid-movmsg01")
	st.PatchSession("sid-movmsg01", store.SessionPatch{State: store.Str("idle"), HasPlugin: store.Bool(true)})
	st.PatchSession("sid-sender01", store.SessionPatch{Machine: store.Str("box"), State: store.Str("busy"), HasPlugin: store.Bool(true)})
	if err := st.LeaveRun(onlyHelper(t, e, "dk-movmsg01")); err != nil {
		t.Fatal(err)
	}
	if why := e.s.movedOn(sessionNow(t, st, "sid-movmsg01")); why == "" {
		t.Fatalf("setup: not moved on (%s)", h.Run)
	}
	st.AddDelivery(store.Delivery{ID: "msg-late", Machine: "box", SessionID: "sid-movmsg01", Nonce: "msglate1", Text: "hi", Kind: messageKind,
		Question: "box:help", FromMachine: "box", FromSession: "sid-sender01", LiveOnly: true})
	e.s.deliverAll(e.ctx)
	d, _ := st.GetDelivery("msg-late")
	told := false
	ds, _ := st.Deliveries("pending")
	for _, x := range ds {
		if x.SessionID == "sid-sender01" && strings.Contains(x.Text, "wasn't delivered") {
			told = true
		}
	}
	if d.Status != "dropped" || !told {
		t.Errorf("message %s, sender told %v", d.Status, told)
	}
}

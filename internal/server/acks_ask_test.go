package server

// The merge of main's laptop acknowledgements (v0.10.4) into Ask: each test
// failed before its fix.

import (
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// A new agent docket starts on a laptop to answer a question is handed out
// at the laptop's sync (main's check that a start is still wanted knew only
// ideas, and expired every helper's).
func TestALaptopGetsANewAgentsStart(t *testing.T) {
	ntfy, _ := fakeNtfy(t)
	e := newEnv(t, trustCfg(ntfy.URL))
	st := e.s.st
	e.captureStarts()
	st.LearnDir("mac", "/Users/c/app", "app", true)
	wake(e, "mac")
	st.UpsertItem(store.Item{ID: "dk-lapst001", Kind: "issue", Source: "cli", Title: "x", Project: "app"})
	mustAsk(t, e, "dk-lapst001", "What is this?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-lapst001")
	if h.Machine != "mac" {
		t.Fatalf("placed on %q (%s)", h.Machine, h.Status)
	}
	reply, err := e.s.Receive("mac", strings.NewReader(`{"_cursor":"","_more":false}`+"\n"), nil, Hashes{Rules: "-", Context: "-", Acks: &Acks{}})
	if err != nil {
		t.Fatal(err)
	}
	got := false
	for _, s := range reply.Starts {
		got = got || (s.Op == "start" && s.Name == h.Run)
	}
	if !got {
		starts, _ := st.Starts("mac", "")
		t.Errorf("the new agent's start wasn't handed out: %+v (starts %+v)", reply.Starts, starts)
	}
}

// A question to the agent that filed an item, on a laptop that never
// acknowledges it, fails once docket stops handing it out: you see it,
// and can try again.
func TestAQuestionALaptopNeverAcknowledgesFails(t *testing.T) {
	e := newEnv(t, pushCfg)
	st := e.s.st
	st.PatchSession("s-lap", store.SessionPatch{Machine: store.Str("laptop"), State: store.Str("idle"), HasPlugin: store.Bool(true)})
	it := record.Item{ID: "dk-lapq0001", Kind: "issue", Title: "Site is down", Project: "w"}
	e.sendFrom(t, "laptop", record.Record{Event: "cli.file", SessionID: "s-lap", Item: &it})
	mustAsk(t, e, "dk-lapq0001", "Restart it?", store.ViaOwn)
	n := 0
	for i := 0; i < 10; i++ {
		got, _ := handed(laptopSync(t, e, nil, false, &Acks{}))
		n += len(got)
		tick(e)
	}
	q := qByText(t, e, "dk-lapq0001", "Restart it?")
	if n == 0 || q.Status != store.AskFailed {
		t.Errorf("handed %d times; the question is %s (%q)", n, q.Status, q.Error)
	}
}

package server

import (
	"testing"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// A machine other people use takes new agents only for its own projects,
// alerts included, and a session there is a helper only by a run docket
// started there.
const askSharedCfg = `person = "Cole"
system_project = "admin"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "lab"
mode = "pull"
ssh = "lab-host"
shared = true
projects = ["robots"]
`

func TestASharedMachineTakesOnlyItsOwnProjectsAgents(t *testing.T) {
	e := newEnv(t, askSharedCfg)
	st := e.s.st
	st.SetDir("lab", "/lab/site", "site")
	st.SetDir("lab", "/lab/robots", "robots")
	st.SetDir("lab", "/lab/docket", e.s.cfg.Ask.DocketProject)
	st.SetDir("box", "/srv/docket", e.s.cfg.Ask.DocketProject)

	sp, _, err := e.s.helperSpot(e.ctx, store.Item{ID: "dk-shr00001", Project: "site", Machine: "lab"}, nil)
	if err != nil || sp.m.Name == "lab" {
		t.Fatalf("another project's agent on the shared machine: %+v %v", sp, err)
	}
	sp, _, err = e.s.helperSpot(e.ctx, store.Item{ID: "dk-shr00002", Project: "robots", Machine: "lab"}, nil)
	if err != nil || sp.m.Name != "lab" || sp.dir != "/lab/robots" {
		t.Fatalf("its own project: %+v %v", sp, err)
	}
	sp, _, err = e.s.helperSpot(e.ctx, store.Item{ID: "dk-shr00003", Source: ingest.SrcWatchdog, Machine: "lab"}, nil)
	if err != nil || sp.m.Name != "box" || sp.dir != "/srv/docket" || sp.about != "lab" {
		t.Fatalf("an alert about it is looked into from the server: %+v %v", sp, err)
	}
}

func TestASharedMachineCantClaimAHelper(t *testing.T) {
	e := newEnv(t, askSharedCfg)
	st := e.s.st
	e.captureStarts()
	st.SetDir("box", "/srv/site", "site")
	st.UpsertItem(store.Item{ID: "dk-shr00010", Kind: "issue", Source: "cli", Title: "x", Project: "site"})
	mustAsk(t, e, "dk-shr00010", "Why?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-shr00010")
	if h.Machine != "box" {
		t.Fatalf("placed on %q", h.Machine)
	}
	r := record.Record{V: 1, ID: "01SHAREDHELPER0000000001", Machine: "lab", Event: "SessionStart", SessionID: "lab-sess-9", Cwd: "/w",
		Env: map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run}}
	secIngest(t, e, "lab", r)
	if sess, _, _ := st.GetSession("lab-sess-9"); sess.Idea != "" || sess.Run != "" {
		t.Fatalf("a session on the shared machine took the helper's place: %+v", sess)
	}
}

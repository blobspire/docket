package server

import (
	"encoding/json"
	"fmt"
	"github.com/blobspire/docket/internal/agentctx"
	"strings"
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

// On a shared machine, the agent docket started there for an item that
// another of your machines filed answers it, with docket add or a done's
// note, as its first message tells it to. That's all: it can't add to the
// item otherwise or close it, and no other session there can do either.
func TestASharedMachinesNewAgentAnswers(t *testing.T) {
	for _, how := range []string{"add", "done"} {
		t.Run(how, func(t *testing.T) {
			e := newEnv(t, `person = "Cole"
system_project = "admin"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "mac"
mode = "push"
[[machine]]
name = "lab"
mode = "pull"
ssh = "lab-host"
shared = true
projects = ["robots"]
`)
			st := e.s.st
			got := e.captureStarts()
			st.SetDir("lab", "/lab/robots", "robots")
			st.LearnDir("mac", "/Users/c/robots", "robots", true)
			st.PatchSession("macsess-0001", store.SessionPatch{Machine: store.Str("mac"), State: store.Str("ended"), HasPlugin: store.Bool(true), Cwd: store.Str("/Users/c/robots")})
			st.UpsertItem(store.Item{ID: "dk-shrans01", Kind: "issue", Source: "cli", Title: "Gripper drift", Project: "robots", Machine: "mac", SessionID: "macsess-0001"})
			mustAsk(t, e, "dk-shrans01", "Why does it drift?", askNew)
			e.s.helpTick(e.ctx)
			h := onlyHelper(t, e, "dk-shrans01")
			if len(*got) != 1 || h.Machine != "lab" {
				t.Fatalf("setup: on %q, starts %+v", h.Machine, *got)
			}
			env := map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run}
			secIngest(t, e, "lab", record.Record{Event: "SessionStart", SessionID: "labsess-0001", Cwd: "/lab/robots", Env: env})
			e.got(t, "dk-shrans01", "labsess-0001")
			// Another session there, and one claiming to be that agent without its run, can't.
			for _, r := range []record.Record{
				{SessionID: "labsess-0002"},
				{SessionID: "labsess-0003", Env: map[string]string{"DOCKET_HELP": h.ID}},
			} {
				secIngest(t, e, "lab", record.Record{Event: "SessionStart", SessionID: r.SessionID, Cwd: "/lab/robots", Env: r.Env})
				p, _ := json.Marshal(map[string]any{"item_id": "dk-shrans01", "text": "Planted.", "record": "docs/planted.md"})
				r.Event, r.Payload = "cli.add", p
				secIngest(t, e, "lab", r)
				r.Event, r.Payload, r.Done = "cli.done", nil, &record.Done{ItemID: "dk-shrans01", Note: "Planted."}
				secIngest(t, e, "lab", r)
			}
			const said = "The encoder slips past 40 C."
			if how == "add" {
				p, _ := json.Marshal(map[string]any{"item_id": "dk-shrans01", "text": said})
				secIngest(t, e, "lab", record.Record{Event: "cli.add", SessionID: "labsess-0001", Payload: p, Env: env})
			} else {
				secIngest(t, e, "lab", record.Record{Event: "cli.done", SessionID: "labsess-0001", Env: env, Done: &record.Done{ItemID: "dk-shrans01", Note: said}})
			}
			if q := qByText(t, e, "dk-shrans01", "Why does it drift?"); q.Status != store.AskAnswered {
				t.Fatalf("its answer was dropped: the question is %s", q.Status)
			}
			talk, _ := st.TalkOn("dk-shrans01")
			it, _, _ := st.GetItem("dk-shrans01")
			for _, m := range talk {
				if m.Who != "you" && m.Text != said {
					t.Errorf("in the conversation: %q", m.Text)
				}
			}
			if it.Status != "open" || it.Body != "" || it.Record != "" {
				t.Fatalf("the item: %s, body %q, record %q", it.Status, it.Body, it.Record)
			}
			// More from it, once nothing is asked, isn't added to the item.
			p, _ := json.Marshal(map[string]any{"item_id": "dk-shrans01", "text": "And another thing."})
			secIngest(t, e, "lab", record.Record{Event: "cli.add", SessionID: "labsess-0001", Payload: p, Env: env})
			if it, _, _ := st.GetItem("dk-shrans01"); it.Body != "" {
				t.Fatalf("added to the item: %q", it.Body)
			}
		})
	}
}

// A new agent on a shared machine is told of the session on another of your
// machines that filed its item as that machine's context.json shows it: by
// [ref], without its folder. On your own machines, as ever, in full.
func TestASharedMachinesNewAgentGetsARef(t *testing.T) {
	for _, shared := range []bool{true, false} {
		t.Run(fmt.Sprint("shared=", shared), func(t *testing.T) {
			cfg := `person = "Cole"
system_project = "admin"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "mac"
mode = "push"
[[machine]]
name = "lab"
mode = "pull"
ssh = "lab-host"
`
			if shared {
				cfg += "shared = true\nprojects = [\"robots\"]\n"
			}
			e := newEnv(t, cfg)
			st := e.s.st
			got := e.captureStarts()
			st.SetDir("lab", "/lab/robots", "robots")
			sid := "0123abcd-1111-2222-3333-444455556666"
			st.PatchSession(sid, store.SessionPatch{Machine: store.Str("mac"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/Users/c/private/notes"), Name: store.Str("notes")})
			st.UpsertItem(store.Item{ID: "dk-shrprm01", Kind: "issue", Source: "cli", Title: "Gripper drift", Project: "robots", Machine: "mac", SessionID: sid, Cwd: "/Users/c/private/notes"})
			mustAsk(t, e, "dk-shrprm01", "Why does it drift?", askNew)
			e.s.helpTick(e.ctx)
			if len(*got) != 1 || (*got)[0].machine != "lab" {
				t.Fatalf("starts: %+v", *got)
			}
			p := (*got)[0].prompt
			full := strings.Contains(p, sid) && strings.Contains(p, "/Users/c/private/notes")
			if shared && (strings.Contains(p, sid) || strings.Contains(p, "/Users/c/private") || !strings.Contains(p, "session ["+agentctx.RefOf(sid)+"] (notes) on mac")) || !shared && !full {
				t.Fatalf("filed by: %q", p[strings.Index(p, "Filed by"):][:200])
			}
		})
	}
}

const sharedAnswerCfg = `person = "Cole"
system_project = "admin"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "mac"
mode = "push"
[[machine]]
name = "lab"
mode = "pull"
ssh = "lab-host"
shared = true
projects = ["robots"]
`

func sharedHelper(t *testing.T) (*env, store.Helper) {
	e := newEnv(t, sharedAnswerCfg)
	st := e.s.st
	got := e.captureStarts()
	st.SetDir("lab", "/lab/robots", "robots")
	st.LearnDir("mac", "/Users/c/robots", "robots", true)
	st.PatchSession("macsess-0001", store.SessionPatch{Machine: store.Str("mac"), State: store.Str("ended"), HasPlugin: store.Bool(true), Cwd: store.Str("/Users/c/robots")})
	st.UpsertItem(store.Item{ID: "dk-shrans02", Kind: "issue", Source: "cli", Title: "Gripper drift", Project: "robots", Machine: "mac", SessionID: "macsess-0001"})
	mustAsk(t, e, "dk-shrans02", "Why does it drift?", askNew)
	e.s.helpTick(e.ctx)
	h := onlyHelper(t, e, "dk-shrans02")
	if len(*got) != 1 || h.Machine != "lab" {
		t.Fatalf("setup: on %q", h.Machine)
	}
	return e, h
}

// The agent docket started on a shared machine for another machine's item
// can answer it, and only that: it attaches no files to it, and it can't
// answer, add to or close another of that machine's items.
func TestASharedMachinesNewAgentOnlyAnswers(t *testing.T) {
	e, h := sharedHelper(t)
	env := map[string]string{"DOCKET_HELP": h.ID, "DOCKET_RUN": h.Run}
	secIngest(t, e, "lab", record.Record{Event: "SessionStart", SessionID: "labsess-0001", Cwd: "/lab/robots", Env: env})
	p, _ := json.Marshal(map[string]any{"item_id": "dk-shrans02",
		"evidence": []record.Evidence{{SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Name: "planted.png", Mime: "image/png", Size: 100}}})
	secIngest(t, e, "lab", record.Record{Event: "cli.add", SessionID: "labsess-0001", Payload: p, Env: env})
	if ev, _ := e.s.st.Evidence("dk-shrans02"); len(ev) != 0 {
		t.Fatalf("a shared machine's agent attached %d file(s) to another machine's item", len(ev))
	}
	// Another of that machine's items, in its projects: nothing.
	e.s.st.UpsertItem(store.Item{ID: "dk-shrans03", Kind: "issue", Source: "cli", Title: "Other", Project: "robots", Machine: "mac", SessionID: "macsess-0001"})
	mustAsk(t, e, "dk-shrans03", "And this?", "")
	p, _ = json.Marshal(map[string]any{"item_id": "dk-shrans03", "text": "Planted."})
	secIngest(t, e, "lab", record.Record{Event: "cli.add", SessionID: "labsess-0001", Payload: p, Env: env})
	secIngest(t, e, "lab", record.Record{Event: "cli.done", SessionID: "labsess-0001", Env: env, Done: &record.Done{ItemID: "dk-shrans03", Note: "Planted."}})
	it, _, _ := e.s.st.GetItem("dk-shrans03")
	talk, _ := e.s.st.TalkOn("dk-shrans03")
	if it.Status != "open" || it.Body != "" || len(talk) != 1 || talk[0].Status == store.AskAnswered {
		t.Fatalf("its other item: %s %q, talk %+v", it.Status, it.Body, talk)
	}
	// Its own item's answer still lands.
	p, _ = json.Marshal(map[string]any{"item_id": "dk-shrans02", "text": "It slips."})
	secIngest(t, e, "lab", record.Record{Event: "cli.add", SessionID: "labsess-0001", Payload: p, Env: env})
	if q := qByText(t, e, "dk-shrans02", "Why does it drift?"); q.Status != store.AskAnswered {
		t.Fatalf("its answer: %s", q.Status)
	}
}

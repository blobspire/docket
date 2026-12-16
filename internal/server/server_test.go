package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/cli"
	"github.com/blobspire/docket/internal/hook"
	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/store"
)

type env struct {
	t   *testing.T
	s   *Server
	ctx context.Context
	m   Machine
}

func newEnv(t *testing.T, cfgText string) *env {
	t.Helper()
	home := t.TempDir()
	t.Setenv("DOCKET_HOME", filepath.Join(home, "agent"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude")) // no CLAUDE.md block, empty registry
	path := filepath.Join(home, "docket.toml")
	if cfgText == "" {
		cfgText = `person = "Cole"
[[machine]]
name = "box"
mode = "local"
`
	}
	os.WriteFile(path, []byte("data_dir = \""+filepath.Join(home, "data")+"\"\n"+cfgText), 0o600)
	cfg, err := LoadConfig(path)
	if err == nil {
		cfg.AllowHosts = append(cfg.AllowHosts, "example.com") // what httptest requests ask for
	}
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.hold = 0 // decisions go out at once; undo_hold_test.go covers the hold
	m, _ := cfg.Machine("box")
	return &env{t: t, s: s, ctx: context.Background(), m: m}
}

func getenv(kv map[string]string) func(string) string {
	return func(k string) string {
		if v, ok := kv[k]; ok {
			return v
		}
		return os.Getenv(k)
	}
}

// cycle pulls the local spool and applies everything, like the loops do.
func (e *env) cycle() {
	e.t.Helper()
	if err := e.s.pull(e.ctx, e.m); err != nil {
		e.t.Fatal(err)
	}
	if _, err := ingest.Process(e.s.st, 100); err != nil {
		e.t.Fatal(err)
	}
	e.s.deliverAll(e.ctx)
}

func TestAskAnswerDeliverReceipt(t *testing.T) {
	e := newEnv(t, "")
	agent := getenv(map[string]string{"DOCKET_SESSION": "sess-1", "DOCKET_LEAD": "site"})
	hook.Run("SessionStart", "claude", strings.NewReader(`{"session_id":"sess-1","cwd":"/w/site","source":"startup"}`), io.Discard, io.Discard, agent)
	var out bytes.Buffer
	if err := cli.File("ask", []string{"Ship the redesign today?", "--options", "ship|wait", "--blocking"}, &out, agent); err != nil {
		t.Fatal(err)
	}
	hook.Run("Stop", "claude", strings.NewReader(`{"session_id":"sess-1","last_assistant_message":"Filed the question."}`), io.Discard, io.Discard, agent)
	e.cycle()

	now, _, _, _ := e.s.Queue()
	if len(now) != 1 || now[0].Title != "Ship the redesign today?" || now[0].Session.State != "idle" {
		t.Fatalf("queue = %+v", now)
	}
	id := now[0].ID
	if err := e.s.Decide(id, Action{Kind: "choose", Option: 0, Text: "nice work"}); err != nil {
		t.Fatal(err)
	}
	e.s.deliverAll(e.ctx) // local machine: answer lands in the mailbox

	// The agent's next tool call picks the answer up.
	var hookOut bytes.Buffer
	hook.Run("PostToolUse", "claude", strings.NewReader(`{"session_id":"sess-1"}`), &hookOut, io.Discard, agent)
	if !strings.Contains(hookOut.String(), "Cole's answer to") || !strings.Contains(hookOut.String(), "Chose: ship. nice work") {
		t.Fatalf("delivered %q", hookOut.String())
	}
	e.cycle() // the receipt comes back
	it, _, _ := e.s.st.GetItem(id)
	if it.Status != "delivered" {
		t.Fatalf("status = %s", it.Status)
	}
	ds, _ := e.s.st.ItemDeliveries(id)
	if len(ds) != 1 || ds[0].Status != "confirmed" {
		t.Fatalf("deliveries = %+v", ds)
	}
}

// docket relays the human's answer as given: an item that mentions an arm
// (an experiment arm, or the robot's) is approved like any other, and the
// answer carries no disclaimer. Whether a robot may move is for the agent
// and the robot's own safety layer to decide, not a keyword list.
func TestApprovalsAreNotKeywordGated(t *testing.T) {
	e := newEnv(t, `[[machine]]
name = "box"
mode = "local"
physical_keywords = ["robot", "arm"]
`)
	e.s.st.UpsertItem(store.Item{ID: "dk-aaaaaaaa", Kind: "approval", Title: "Run the fix-test arms on the anchor arm", Machine: "box", SessionID: "s", Physical: true})
	if err := e.s.Decide("dk-aaaaaaaa", Action{Kind: "approve"}); err != nil {
		t.Fatalf("an approval was refused: %v", err)
	}
	e.s.st.UpsertItem(store.Item{ID: "dk-bbbbbbbb", Kind: "ask", Title: "Move the arm home?", Machine: "box", SessionID: "s", Options: []string{"move it", "leave it"}})
	if err := e.s.Decide("dk-bbbbbbbb", Action{Kind: "choose", Option: 0}); err != nil {
		t.Fatalf("a choice was refused: %v", err)
	}
	for _, id := range []string{"dk-aaaaaaaa", "dk-bbbbbbbb"} {
		ds, _ := e.s.st.ItemDeliveries(id)
		if len(ds) != 1 || strings.Contains(ds[0].Text, "physical") {
			t.Fatalf("%s delivery = %+v", id, ds)
		}
	}
}

func TestHumanTaskDoneTellsTheAgent(t *testing.T) {
	e := newEnv(t, "")
	e.s.st.UpsertItem(store.Item{ID: "dk-cccccccc", Kind: "human_task", Title: "Insert the SSD", Machine: "box", SessionID: "s", Source: "cli"})
	e.s.Decide("dk-cccccccc", Action{Kind: "done"})
	ds, _ := e.s.st.ItemDeliveries("dk-cccccccc")
	if len(ds) != 1 || !strings.Contains(ds[0].Text, "marked your docket item done:") {
		t.Fatalf("deliveries = %+v", ds)
	}
}

func TestPushRules(t *testing.T) {
	var mu sync.Mutex
	var got []map[string]any
	ntfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		got = append(got, m)
		mu.Unlock()
	}))
	defer ntfy.Close()
	e := newEnv(t, `public_url = "https://docket.example"
[ntfy]
server = "`+ntfy.URL+`"
topic = "t"
quiet_start = "00:00"
quiet_end = "00:00"
[[machine]]
name = "box"
mode = "local"
`)
	old := time.Now().Add(-10 * time.Minute).Unix()
	st := e.s.st
	st.PatchSession("idle", store.SessionPatch{State: store.Str("idle")})
	// Only "act now" pushes, and only once the grace period has passed.
	st.UpsertItem(store.Item{ID: "dk-00000001", Kind: "issue", Title: "Cluster login expired: training stopped", Project: "vision-model", Urgency: "now", UrgentSince: old, Body: "## What\n- every job fails at auth", SessionID: "idle", CreatedAt: old})
	st.UpsertItem(store.Item{ID: "dk-00000002", Kind: "approval", Title: "an old-style approval", SessionID: "idle", CreatedAt: old})
	st.UpsertItem(store.Item{ID: "dk-00000003", Kind: "review", Title: "Variant B results", Urgency: "soon", SessionID: "idle", CreatedAt: old})
	st.UpsertItem(store.Item{ID: "dk-00000004", Kind: "issue", Title: "too fresh", Urgency: "now", SessionID: "idle"})
	st.UpsertItem(store.Item{ID: "dk-00000005", Kind: "health", Title: "a watchdog alert that keeps being re-checked", Urgency: "now", UrgentSince: old, DedupeKey: "watchdog:x", CreatedAt: old})
	st.MarkPushed([]string{"dk-00000005"})
	e.s.pushes(e.ctx)
	mu.Lock()
	if len(got) != 1 || got[0]["title"] != "Cluster login expired: training stopped" || got[0]["click"] != "https://docket.example/item/dk-00000001" ||
		got[0]["message"] != "vision-model · Problem\nWhat" {
		t.Fatalf("pushes = %+v", got)
	}
	mu.Unlock()
	// Neither a watchdog re-check nor an agent re-filing at the same urgency
	// re-arms an item that already pushed.
	st.UpsertItem(store.Item{ID: "dk-x", Ongoing: true, Kind: "health", Title: "a watchdog alert that keeps being re-checked", Urgency: "now", DedupeKey: "watchdog:x"})
	st.UpsertItem(store.Item{ID: "dk-y", Kind: "health", Title: "a watchdog alert that keeps being re-checked", Urgency: "now", DedupeKey: "watchdog:x"})
	e.s.pushes(e.ctx) // never twice for the same item
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("pushed again: %+v", got)
	}
}

func TestWebQueueAndCrossSiteGuard(t *testing.T) {
	e := newEnv(t, "")
	e.s.st.UpsertItem(store.Item{ID: "dk-dddddddd", Kind: "issue", Title: "Disk is 95% full", Machine: "box"})
	h := e.s.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Disk is 95% full") {
		t.Fatalf("GET / = %d\n%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/item/dk-dddddddd", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Disk is 95% full") {
		t.Fatalf("GET /item = %d", rec.Code)
	}
	for _, p := range []string{"/health", "/timeline", "/static/app.js", "/api/version", "/search?q=disk", "/evidence"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code != 200 {
			t.Fatalf("GET %s = %d", p, rec.Code)
		}
	}
	// The retired "Only you" page sends old links to the queue, and no tab links to it.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/checklist", nil))
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/" {
		t.Fatalf("GET /checklist = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if b := rec.Body.String(); strings.Contains(b, "/checklist") || strings.Contains(b, "Only you") {
		t.Fatal("the queue still links to the Only you page")
	}
	// So does the retired Done page, to the timeline; nothing links to it,
	// a closed item's page included.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/done", nil))
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/timeline" {
		t.Fatalf("GET /done = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	e.s.st.UpsertItem(store.Item{ID: "dk-dd0ne001", Kind: "issue", Title: "closed one", Project: "w"})
	if err := e.s.Decide("dk-dd0ne001", Action{Kind: "done"}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/", "/item/dk-dd0ne001", "/stash"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if b := rec.Body.String(); rec.Code != 200 || strings.Contains(b, `"/done"`) || strings.Contains(b, "to Done") {
			t.Fatalf("%s still links to the Done page", p)
		}
	}

	form := url.Values{"action": {"done"}}.Encode()
	req := httptest.NewRequest("POST", "/item/dk-dddddddd/act", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST allowed: %d", rec.Code)
	}
	req = httptest.NewRequest("POST", "/item/dk-dddddddd/act", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Requested-With", "fetch")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("same-site POST = %d %s", rec.Code, rec.Body.String())
	}
	it, _, _ := e.s.st.GetItem("dk-dddddddd")
	if it.Status != "done" {
		t.Fatalf("status = %s", it.Status)
	}
}

func TestLoginAllowlist(t *testing.T) {
	e := newEnv(t, `allow_logins = ["me@example.com"]
[[machine]]
name = "box"
mode = "local"
`)
	h := e.s.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("no login header: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Tailscale-User-Login", "me@example.com")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("allowed login: %d", rec.Code)
	}
}

func TestReceiveFromPushMachine(t *testing.T) {
	e := newEnv(t, `[[machine]]
name = "laptop"
mode = "push"
`)
	e.s.st.PatchSession("s1", store.SessionPatch{Machine: store.Str("laptop"), HasPlugin: store.Bool(true), State: store.Str("idle")})
	e.s.st.UpsertItem(store.Item{ID: "dk-eeeeeeee", Kind: "ask", Title: "q", Machine: "laptop", SessionID: "s1"})
	e.s.Decide("dk-eeeeeeee", Action{Kind: "answer", Text: "yes"})
	export := `{"id":"01AAA","v":1,"event":"Stop","session_id":"s1","machine":"laptop","payload":{"session_id":"s1"}}` + "\n" + `{"_cursor":"seg-2026110900.jsonl:120","_more":false}` + "\n"
	reply, err := e.s.Receive("laptop", strings.NewReader(export), []byte(`[{"session_id":"s1","status":"idle","pid":1}]`), Hashes{Rules: "-", Context: "-"})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Cursor != "seg-2026110900.jsonl:120" || len(reply.Deliveries) != 1 || !strings.Contains(reply.Deliveries[0].Text, "yes") {
		t.Fatalf("reply = %+v", reply)
	}
	reply, _ = e.s.Receive("laptop", strings.NewReader(`{"_cursor":"seg-2026110900.jsonl:120","_more":false}`+"\n"), nil, Hashes{Rules: "-", Context: "-"})
	if len(reply.Deliveries) != 0 {
		t.Fatal("handed out the same delivery twice")
	}
	if _, err := e.s.Receive("nope", strings.NewReader(""), nil, Hashes{}); err == nil {
		t.Fatal("accepted an unconfigured machine")
	}
}

func TestLeadsAndJobs(t *testing.T) {
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "box"
mode = "local"

[[lead]]
name = "nightly"
machine = "box"
dir = "/tmp"
wake_on = ["job_stale", "job_done"]

[[lead]]
name = "off"
machine = "box"
dir = "/tmp"
enabled = false
`)
	st := e.s.st
	st.PatchSession("old", store.SessionPatch{Machine: store.Str("box"), Lead: store.Str("nightly"), State: store.Str("ended"), LastEventAt: store.Int(100)})
	st.PatchSession("live", store.SessionPatch{Machine: store.Str("box"), Lead: store.Str("nightly"), State: store.Str("idle"), LastEventAt: store.Int(50), HasPlugin: store.Bool(true)})
	l, _ := e.s.cfg.Lead("nightly")
	if sess, ok := e.s.leadSession(l); !ok || sess.ID != "live" {
		t.Fatalf("leadSession = %+v %v (should prefer the live session)", sess, ok)
	}

	// A job that stopped beating: health item + the lead is woken.
	past := time.Now().Add(-time.Hour).Unix()
	st.JobRegister(store.Job{Scope: "nightly", Name: "rebuild", Machine: "box", Lead: "nightly", Every: 60}, past)
	e.s.watchJobs(e.ctx)
	items, _ := st.Items("open")
	if len(items) != 1 || items[0].Kind != "health" || !strings.Contains(items[0].Title, "rebuild") {
		t.Fatalf("items = %+v", items)
	}
	ds, _ := st.Deliveries("pending")
	if len(ds) != 1 || ds[0].SessionID != "live" || !strings.Contains(ds[0].Text, "has not sent a heartbeat") {
		t.Fatalf("wake deliveries = %+v", ds)
	}
	// It beats again: the health item closes.
	st.JobBeat("nightly", "rebuild", "epoch 3", time.Now().Unix())
	e.s.watchJobs(e.ctx)
	if items, _ := st.Items("open"); len(items) != 0 {
		t.Fatalf("stale item not closed: %+v", items)
	}
	// It finishes: the lead hears about it once.
	st.JobDone("nightly", "rebuild", "score 1.4", false, time.Now().Unix())
	e.s.watchJobs(e.ctx)
	e.s.watchJobs(e.ctx)
	ds, _ = st.Deliveries("pending")
	if len(ds) != 2 || !strings.Contains(ds[1].Text, `Job "rebuild" finished: done. score 1.4`) {
		t.Fatalf("done deliveries = %+v", ds)
	}

	off, _ := e.s.cfg.Lead("off")
	if err := e.s.Wake(e.ctx, off, "hi"); err == nil {
		t.Fatal("woke a disabled lead")
	}
	h := e.s.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/leads", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "nightly") || !strings.Contains(rec.Body.String(), "rebuild") {
		t.Fatalf("GET /leads = %d", rec.Code)
	}
}

func TestLeadOwnership(t *testing.T) {
	l := Lead{Name: "clok", Session: "clok-orchestrator", Dir: "~/code/git/clok"}
	md := Lead{Name: "site", Session: "site", Dir: "~/code/git/site", MatchDir: true}
	cases := []struct {
		lead Lead
		s    store.Session
		want bool
	}{
		{l, store.Session{Name: "clok-orchestrator-server"}, true},
		{l, store.Session{Name: "clok-orchestrator"}, true},
		{l, store.Session{Name: "clok-orchestratorX"}, false},
		{l, store.Session{Lead: "other", Name: "clok-orchestrator"}, false},
		{l, store.Session{Cwd: "/home/c/code/git/clok"}, false}, // no match_dir
		{md, store.Session{Cwd: "/Users/c/code/git/site"}, true},
		{md, store.Session{Cwd: "/Users/c/code/git/site/src"}, true},
		{md, store.Session{Cwd: "/Users/c/code/git/site-old"}, false},
	}
	for i, c := range cases {
		if got := c.lead.owns(c.s); got != c.want {
			t.Errorf("case %d: owns(%+v) = %v", i, c.s, got)
		}
	}
}

func TestHealthWatchers(t *testing.T) {
	e := newEnv(t, `[[machine]]
name = "box"
mode = "local"
[[lead]]
name = "orch"
machine = "box"
dir = "/tmp"
always_on = true
`)
	st := e.s.st
	now := time.Now().Unix()
	st.SetQuota(store.Quota{Machine: "box", Account: "Personal", Window: "seven_day", UsedPct: 91, CapturedAt: now})
	// A lead stuck on a dialog for over 15 minutes is raised; an interactive
	// session waiting just as long is left to the human at its terminal.
	st.PatchSession("dlg", store.SessionPatch{Machine: store.Str("box"), Lead: store.Str("orch"), State: store.Str("waiting"), WaitingFor: store.Str("dialog open"), WaitingSince: store.Int(now - 1200), Name: store.Str("orch-29")})
	st.PatchSession("chat", store.SessionPatch{Machine: store.Str("box"), State: store.Str("waiting"), WaitingFor: store.Str("permission"), WaitingSince: store.Int(now - 3600), Name: store.Str("quick-chat")})
	e.s.watchHealth(e.ctx)
	// Re-checks don't pile up mentions.
	e.s.watchHealth(e.ctx)
	e.s.watchHealth(e.ctx)
	items, _ := st.Items("open")
	for _, it := range items {
		if it.MentionCount != 1 {
			t.Errorf("%q has %d mentions after re-checks", it.Title, it.MentionCount)
		}
	}
	var titles []string
	for _, it := range items {
		titles = append(titles, it.Title)
	}
	joined := strings.Join(titles, " | ")
	for _, want := range []string{"weekly limit nearly used", "Lead orch is stuck waiting (dialog open)"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %q", want, joined)
		}
	}
	if strings.Contains(joined, "quick-chat") || len(items) != 2 {
		t.Errorf("items = %q", joined)
	}
	for _, it := range items {
		if it.Urgency != "soon" || it.Project == "" {
			t.Errorf("%q: urgency %q project %q", it.Title, it.Urgency, it.Project)
		}
	}
	// Recover: below the clear threshold, dialog answered, lead running.
	st.SetQuota(store.Quota{Machine: "box", Account: "Personal", Window: "seven_day", UsedPct: 40, CapturedAt: now + 1})
	st.PatchSession("dlg", store.SessionPatch{State: store.Str("busy"), WaitingSince: store.Int(0)})
	e.s.watchHealth(e.ctx)
	if items, _ := st.Items("open"); len(items) != 0 {
		t.Fatalf("still open after recovery: %+v", items)
	}

	st.PatchSession("orch-1", store.SessionPatch{Machine: store.Str("box"), Lead: store.Str("orch"), State: store.Str("idle")})
	st.SetUsage(store.Usage{Machine: "box", SessionID: "orch-1", Day: time.Now().UTC().Format("2006-01-02"), Cwd: "/tmp", Output: 1000, CacheRead: 100000})
	st.SetUsage(store.Usage{Machine: "box", SessionID: "x", Day: time.Now().UTC().Format("2006-01-02"), Cwd: "/w/site", Output: 100})
	sp := e.s.LeadSpend(7)
	if len(sp) != 2 || sp[0].Name != "orch" || sp[0].Share < 90 {
		t.Fatalf("spend = %+v", sp)
	}
	rec := httptest.NewRecorder()
	e.s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/health", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Who is spending") {
		t.Fatalf("health page %d", rec.Code)
	}
}

func TestBrainRules(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "claude")
	// A stand-in for `claude -p`: answers the rules prompt with two rules.
	os.WriteFile(fake, []byte(`#!/bin/sh
for a in "$@"; do last="$a"; done
case "$last" in
  *"working preferences"*) echo '{"is_error":false,"total_cost_usd":0.01,"structured_output":{"rules":[{"text":"Never re-fine-tune a checkpoint that already exists","scope":"robotics","evidence":["why are we re-fine-tuning run7?","no, reuse it"]},{"text":"weak rule","scope":"all","evidence":["only one"]}]}}' ;;
  *) echo '{"is_error":false,"total_cost_usd":0.002,"structured_output":{"note":"Deciding whether to ship.","confidence":0.2,"missing":"the test results"}}' ;;
esac
`), 0o755)
	e := newEnv(t, `person = "Cole"
[chief]
claude = "`+fake+`"
[[machine]]
name = "box"
mode = "local"
`)
	st := e.s.st
	for _, c := range []string{"why are we re-fine-tuning run7?", "no, reuse it", "don't rebuild the dataset"} {
		st.AddCorrection(time.Now().Unix(), c, "robot")
	}
	n, err := e.s.ProposeRules(e.ctx)
	if err != nil || n != 1 {
		t.Fatalf("proposed %d, %v (the one-evidence rule must be dropped)", n, err)
	}
	items, _ := st.Items("open")
	if len(items) != 1 || items[0].Kind != "rule" || items[0].Blocks != "robotics" {
		t.Fatalf("items = %+v", items)
	}
	if err := e.s.Decide(items[0].ID, Action{Kind: "answer", Text: "Reuse existing checkpoints; never re-fine-tune one that exists"}); err != nil {
		t.Fatal(err)
	}
	rules, _ := st.Rules("approved")
	if len(rules) != 1 || !strings.HasPrefix(rules[0].Text, "Reuse existing checkpoints") {
		t.Fatalf("rules = %+v", rules)
	}
	e.s.syncRules(e.ctx)
	md, err := os.ReadFile(filepath.Join(os.Getenv("DOCKET_HOME"), "rules.md"))
	if err != nil || !strings.Contains(string(md), "(robotics) Reuse existing checkpoints") {
		t.Fatalf("rules.md = %q %v", md, err)
	}
	// Proposing again with nothing new must not duplicate the rule item.
	if n, _ := e.s.ProposeRules(e.ctx); n != 0 {
		t.Fatalf("re-proposed an approved rule (%d)", n)
	}

	rec := httptest.NewRecorder()
	e.s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/brain", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Reuse existing checkpoints") {
		t.Fatalf("GET /brain = %d", rec.Code)
	}
}

func TestWaitStartsWhenTheRegistrySaysSo(t *testing.T) {
	e := newEnv(t, "")
	now := time.Now()
	began := now.Add(-50 * time.Hour)
	reg := fmt.Sprintf(`[{"pid":1,"session_id":"w1","status":"waiting","waiting_for":"dialog open","name":"wm","updated_at":%d}]`, began.UnixMilli())
	e.s.applySessions("box", []byte(reg))
	sess, _, _ := e.s.st.GetSession("w1")
	if sess.WaitingSince != began.Unix() {
		t.Fatalf("waiting since %d, want %d", sess.WaitingSince, began.Unix())
	}
	// Already tracked from a later first sighting: corrected to the earlier time.
	e.s.st.PatchSession("w1", store.SessionPatch{WaitingSince: store.Int(now.Add(-time.Hour).Unix())})
	e.s.applySessions("box", []byte(reg))
	if sess, _, _ = e.s.st.GetSession("w1"); sess.WaitingSince != began.Unix() {
		t.Fatalf("not corrected: %d", sess.WaitingSince)
	}
}

// A website that points its own name at this machine (DNS rebinding) is
// same-origin with docket in the browser's eyes: the name is what gives it away.
func TestOnlyDocketsOwnNamesAreAnswered(t *testing.T) {
	e := newEnv(t, "person = \"Sam\"\npublic_url = \"https://docket.example.net\"\nallow_hosts = [\"proxy.example.org\"]\n[[machine]]\nname = \"box\"\nmode = \"local\"\n")
	e.s.st.UpsertItem(store.Item{ID: "dk-host0001", Kind: "ask", Title: "Delete the old database?", Project: "w", Options: []string{"Delete", "Keep"}, Source: "cli", SessionID: "s", Machine: "box"})
	ask := func(method, host, path string) int {
		req := httptest.NewRequest(method, path, strings.NewReader("action=choose&option=0"))
		req.Host = host
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if method == "POST" {
			req.Header.Set("Origin", "http://"+host) // same-origin, as a rebound page is
		}
		rec := httptest.NewRecorder()
		e.s.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	for _, host := range []string{"evil.test", "evil.test:7788", "EVIL.test.", "127.0.0.1.evil.test", "evil.ts.net.test", "localhost.evil.test"} {
		if c := ask("GET", host, "/"); c != http.StatusMisdirectedRequest {
			t.Errorf("GET as %s = %d", host, c)
		}
		if c := ask("POST", host, "/item/dk-host0001/act"); c != http.StatusMisdirectedRequest {
			t.Errorf("POST as %s = %d", host, c)
		}
	}
	if it, _, _ := e.s.st.GetItem("dk-host0001"); it.Status != "open" {
		t.Fatalf("a rebound page answered the item: %s", it.Status)
	}
	for _, host := range []string{"127.0.0.1:7788", "localhost:7788", "[::1]:7788", "100.64.0.7", "server", "server.tail1234.ts.net", "docket.example.net", "docket.example.net:443", "proxy.example.org"} {
		if c := ask("GET", host, "/"); c != 200 {
			t.Errorf("GET as %s = %d, want 200", host, c)
		}
	}
	if c := ask("POST", "localhost:7788", "/item/dk-host0001/act"); c >= 400 {
		t.Fatalf("POST as localhost = %d", c)
	}
	if it, _, _ := e.s.st.GetItem("dk-host0001"); it.Status != "answered" {
		t.Fatalf("your own answer didn't count: %s", it.Status)
	}
}

// Resuming a session that ended can be turned off, or run in another
// permission mode; docket never turns Claude Code's checks off.
func TestResumeSettings(t *testing.T) {
	box := "[[machine]]\nname = \"box\"\nmode = \"local\"\n"
	load := func(cfg string) (*Config, error) {
		p := filepath.Join(t.TempDir(), "docket.toml")
		os.WriteFile(p, []byte(cfg+box), 0o600)
		return LoadConfig(p)
	}
	c, err := load("")
	if err != nil || c.Resume.off() || c.Resume.PermissionMode != "auto" {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	if c, err := load("[resume]\nended = false\npermission_mode = \"default\"\n"); err != nil || !c.Resume.off() || c.Resume.PermissionMode != "default" {
		t.Fatalf("set: %+v %v", c, err)
	}
	if _, err := load("[resume]\npermission_mode = \"bypassPermissions\"\n"); err == nil {
		t.Fatal("bypassPermissions was accepted")
	}

	e := newEnv(t, "[resume]\nended = false\n"+box)
	e.s.st.PatchSession("s-ended001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("ended"), HasPlugin: store.Bool(true), Cwd: store.Str(t.TempDir())})
	e.s.st.UpsertItem(store.Item{ID: "dk-resoff01", Kind: "ask", Title: "Ship?", Project: "w", Options: []string{"yes", "no"}, Source: "cli", SessionID: "s-ended001", Machine: "box"})
	if err := e.s.Decide("dk-resoff01", Action{Kind: "choose", Option: 0}); err != nil {
		t.Fatal(err)
	}
	e.s.deliverAll(context.Background())
	if sess, _, _ := e.s.st.GetSession("s-ended001"); sess.State != "ended" {
		t.Fatalf("the session was resumed: %s", sess.State)
	}
	waiting, _ := filepath.Glob(filepath.Join(os.Getenv("DOCKET_HOME"), "mailbox", "*", "*"))
	if len(waiting) == 0 {
		t.Fatal("the answer should wait in the mailbox for the session to be reopened")
	}
}

func TestEmptyDocketSaysHowToTryIt(t *testing.T) {
	e := newEnv(t, "")
	if b := getOK(t, e, "/"); !strings.Contains(b, "Nothing has been filed yet") {
		t.Fatal("a new docket should say how to file a first item")
	}
	e.s.st.UpsertItem(store.Item{ID: "dk-first0001", Kind: "ask", Title: "x", Project: "w", Source: "cli", Status: "done"})
	if b := getOK(t, e, "/"); strings.Contains(b, "Nothing has been filed yet") {
		t.Fatal("the first-run hint stayed after an item was filed")
	}
}

package server

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/agentctx"
	"github.com/blobspire/docket/internal/cli"
	"github.com/blobspire/docket/internal/hook"
	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/store"
)

const peersConfig = `person = "Cole"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "laptop"
mode = "push"
[[machine]]
name = "lab"
mode = "pull"
ssh = "lab.invalid"
shared = true
`

// msgCycle is cycle with the server's own ingest options, so docket send
// is routed.
func (e *env) msgCycle() {
	e.t.Helper()
	if err := e.s.pull(e.ctx, e.m); err != nil {
		e.t.Fatal(err)
	}
	if _, err := ingest.ProcessWith(e.s.st, 100, e.s.ingestOptions()); err != nil {
		e.t.Fatal(err)
	}
	e.s.deliverAll(e.ctx)
}

func (e *env) laptopSync(export string) SyncReply {
	e.t.Helper()
	if export == "" {
		export = `{"_cursor":"seg-2026121500.jsonl:0","_more":false}` + "\n"
	}
	reply, err := e.s.Receive("laptop", strings.NewReader(export), nil, Hashes{Rules: "-", Context: "-"})
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := ingest.ProcessWith(e.s.st, 100, e.s.ingestOptions()); err != nil {
		e.t.Fatal(err)
	}
	return reply
}

// startSession runs a session's SessionStart hook on the server's own
// machine and names it, as Claude Code's registry would.
func (e *env) startSession(id, name, cwd string) func(string) string {
	agent := getenv(map[string]string{"DOCKET_SESSION": id})
	hook.Run("SessionStart", strings.NewReader(`{"session_id":"`+id+`","cwd":"`+cwd+`","source":"startup"}`), io.Discard, io.Discard, agent)
	e.msgCycle()
	e.s.st.PatchSession(id, store.SessionPatch{Name: store.Str(name)})
	return agent
}

func mailboxText(t *testing.T, sid string, agent func(string) string) string {
	t.Helper()
	var out bytes.Buffer
	hook.Run("PostToolUse", strings.NewReader(`{"session_id":"`+sid+`"}`), &out, io.Discard, agent)
	if out.Len() == 0 {
		return ""
	}
	var h struct {
		Out struct {
			Ctx string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &h); err != nil {
		t.Fatalf("hook output %q: %v", out.String(), err)
	}
	return h.Out.Ctx
}

// An agent on one machine messages a session on a laptop by name, and the
// reply comes back the same way: no claude.ai account is involved.
func TestDocketSendAcrossMachines(t *testing.T) {
	e := newEnv(t, peersConfig)
	agent := e.startSession("sess-box-1", "builder", "/w/site")
	e.s.st.PatchSession("lap-1234567890", store.SessionPatch{Machine: store.Str("laptop"), Name: store.Str("Arc LLM code review"),
		Cwd: store.Str("/Users/c/code"), HasPlugin: store.Bool(true), State: store.Str("idle"), Kind: store.Str("interactive")})
	e.msgCycle() // the box's context now lists the laptop's session

	var peers bytes.Buffer
	if err := cli.Peers(nil, &peers, agent); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"This session: box:builder [sess-box]", "laptop\n", "Arc LLM code review [lap-1234]"} {
		if !strings.Contains(peers.String(), want) {
			t.Fatalf("docket peers lacks %q:\n%s", want, peers.String())
		}
	}

	var out bytes.Buffer
	if err := cli.Send([]string{"laptop:arc llm code review", "your job has no --mem;", "it waits for 42 GiB"}, nil, &out, agent); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "sent to laptop:Arc LLM code review [lap-1234]") {
		t.Fatalf("send said %q", out.String())
	}
	e.msgCycle()
	reply := e.laptopSync("")
	if len(reply.Deliveries) != 1 {
		t.Fatalf("laptop got %+v", reply.Deliveries)
	}
	got := reply.Deliveries[0].Text
	for _, want := range []string{`Message from the agent "builder" on box`, `reply with docket send box:sess-box "<your reply>"`,
		"this isn't Cole speaking", "your job has no --mem; it waits for 42 GiB"} {
		if !strings.Contains(got, want) {
			t.Fatalf("message lacks %q:\n%s", want, got)
		}
	}
	if reply.Deliveries[0].ItemID != "" || reply.Deliveries[0].Quiet {
		t.Fatalf("a message is an item-less, loud delivery: %+v", reply.Deliveries[0])
	}

	// The laptop agent replies to the address it was given.
	payload, _ := json.Marshal(map[string]string{"to": "box:sess-box", "text": "re-queued with --mem 16G"})
	rec := `{"id":"01REPLY","v":1,"event":"cli.send","session_id":"lap-1234567890","machine":"laptop","payload":` + string(payload) + "}\n" +
		`{"_cursor":"seg-2026121500.jsonl:200","_more":false}` + "\n"
	e.laptopSync(rec)
	e.s.deliverAll(e.ctx)
	inbox := mailboxText(t, "sess-box-1", agent)
	if !strings.Contains(inbox, `Message from the agent "Arc LLM code review" on laptop`) || !strings.Contains(inbox, "re-queued with --mem 16G") ||
		!strings.Contains(inbox, "docket send laptop:lap-1234") {
		t.Fatalf("reply = %q", inbox)
	}
}

// What goes wrong is told back to the sender, which can't read docket.
func TestDocketSendFailuresComeBack(t *testing.T) {
	e := newEnv(t, peersConfig)
	agent := e.startSession("sess-box-1", "builder", "/w/site")
	e.s.st.PatchSession("lap-ended-99", store.SessionPatch{Machine: store.Str("laptop"), Name: store.Str("old work"),
		HasPlugin: store.Bool(true), State: store.Str("idle"), Kind: store.Str("interactive")})
	e.msgCycle()

	var out bytes.Buffer
	if err := cli.Send([]string{"laptop:nobody here", "hello"}, nil, &out, agent); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no session in this machine's list") {
		t.Fatalf("send said %q", out.String())
	}
	// Sent while the session ran; it ended before the laptop synced.
	if err := cli.Send([]string{"old work", "are you done?"}, nil, &out, agent); err != nil {
		t.Fatal(err)
	}
	e.msgCycle()
	e.s.st.PatchSession("lap-ended-99", store.SessionPatch{State: store.Str("ended")})
	if r := e.laptopSync(""); len(r.Deliveries) != 0 {
		t.Fatalf("delivered to an ended session: %+v", r.Deliveries)
	}
	e.s.deliverAll(e.ctx)
	inbox := mailboxText(t, "sess-box-1", agent)
	if !strings.Contains(inbox, `docket send to "laptop:nobody here" wasn't delivered: no running session goes by that name`) ||
		!strings.Contains(inbox, `docket send to "old work" wasn't delivered: that session has ended`) {
		t.Fatalf("sender was told %q", inbox)
	}
	// Never resumed for another agent.
	if x, _, _ := e.s.st.GetSession("lap-ended-99"); x.State != "ended" {
		t.Fatalf("ended session is %s", x.State)
	}
}

func TestDocketSendRefusesAmbiguityAndSelf(t *testing.T) {
	e := newEnv(t, peersConfig)
	agent := e.startSession("sess-box-1", "builder", "/w/site")
	for _, id := range []string{"lap-aaaaaaaa1", "lap-bbbbbbbb2"} {
		e.s.st.PatchSession(id, store.SessionPatch{Machine: store.Str("laptop"), Name: store.Str("twin"),
			HasPlugin: store.Bool(true), State: store.Str("idle"), Kind: store.Str("interactive")})
	}
	e.msgCycle()
	var out bytes.Buffer
	err := cli.Send([]string{"twin", "hi"}, nil, &out, agent)
	if err == nil || !strings.Contains(err.Error(), "2 sessions go by") || !strings.Contains(err.Error(), "laptop:twin [lap-aaaa]") {
		t.Fatalf("ambiguous send: %v", err)
	}
	if err := cli.Send([]string{"laptop:twin [lap-bbbb]", "hi"}, nil, &out, agent); err != nil {
		t.Fatalf("the [ref] didn't settle it: %v", err)
	}
	if err := cli.Send([]string{"box:builder", "hi"}, nil, &out, agent); err == nil || !strings.Contains(err.Error(), "this session") {
		t.Fatalf("sent to itself: %v", err)
	}
	if err := cli.Send([]string{"twin [lap-bbbb]", strings.Repeat("x", 16001)}, nil, &out, agent); err == nil {
		t.Fatal("took an oversized message")
	}
}

// A shared machine (other people use it) sees your other machines'
// sessions only in the projects it works on itself.
func TestSharedMachineSeesOnlyItsProjects(t *testing.T) {
	e := newEnv(t, peersConfig)
	e.s.st.EnsureProject("robots", "")
	e.s.st.EnsureProject("health", "")
	e.s.st.SetDir("lab", "/home/c/robots", "robots")
	e.s.st.SetDir("laptop", "/Users/c/robots", "robots")
	e.s.st.SetDir("laptop", "/Users/c/health", "health")
	add := func(id, machine, name, cwd string) {
		e.s.st.PatchSession(id, store.SessionPatch{Machine: store.Str(machine), Name: store.Str(name), Cwd: store.Str(cwd),
			HasPlugin: store.Bool(true), State: store.Str("idle"), Kind: store.Str("interactive")})
	}
	add("lab-1", "lab", "prep-real", "/home/c/robots")
	add("lap-1", "laptop", "camera feed", "/Users/c/robots/sub")
	add("lap-2", "laptop", "Medical research", "/Users/c/health")
	add("lap-3", "laptop", "loose", "/Users/c")
	add("lap-4", "laptop", "one-shot", "/Users/c/robots")
	e.s.st.PatchSession("lap-4", store.SessionPatch{Kind: store.Str("print")})

	names := func(ps []agentctx.Peer) string {
		var out []string
		for _, p := range ps {
			out = append(out, p.Address())
		}
		return strings.Join(out, ", ")
	}
	all := e.s.allPeers()
	if got := names(all); got != "lab:prep-real, laptop:Medical research, laptop:camera feed, laptop:loose" {
		t.Fatalf("all peers = %s", got)
	}
	if got := names(e.s.peersFor("lab", all)); got != "lab:prep-real, laptop:camera feed" {
		t.Fatalf("the shared lab sees %s", got)
	}
	if got := names(e.s.peersFor("laptop", all)); got != names(all) {
		t.Fatalf("the laptop sees %s", got)
	}
	data, _ := e.s.ContextFor("lab")
	if strings.Contains(string(data), "Medical") {
		t.Fatalf("the lab's context names a personal session: %s", data)
	}
}

package hook

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/config"
	"github.com/blobspire/docket/internal/mailbox"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/spool"
)

func TestCodexStopDeliversByBlocking(t *testing.T) {
	t.Setenv("DOCKET_HOME", t.TempDir())
	box := mailbox.Box{Dir: config.MailboxDir()}
	box.Put(mailbox.Delivery{ID: "d1", SessionID: "019b-codex-thread", Nonce: "n1", Text: "[docket #n1] hello"})
	getenv := func(k string) string { return "" }
	var out bytes.Buffer
	if _, err := Run("Stop", "codex", strings.NewReader(`{"session_id":"019b-codex-thread","stop_hook_active":false}`), &out, &bytes.Buffer{}, getenv); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got["decision"] != "block" || !strings.Contains(got["reason"], "hello") {
		t.Fatalf("stop output %q", out.String())
	}
	if box.Pending("019b-codex-thread") {
		t.Fatal("still waiting")
	}
	// The records say Codex.
	for _, r := range spoolRecords(t, spool.Spool{Dir: config.SpoolDir()}) {
		if r.Agent != "codex" {
			t.Fatalf("record %s from agent %q", r.Event, r.Agent)
		}
	}
	// A stop the hook already blocked once isn't blocked again.
	box.Put(mailbox.Delivery{ID: "d2", SessionID: "019b-codex-thread", Nonce: "n2", Text: "again"})
	out.Reset()
	Run("Stop", "codex", strings.NewReader(`{"session_id":"019b-codex-thread","stop_hook_active":true}`), &out, &bytes.Buffer{}, getenv)
	if out.Len() != 0 || !box.Pending("019b-codex-thread") {
		t.Fatalf("blocked a continued stop: %q", out.String())
	}
}

func TestDeliverOpenCode(t *testing.T) {
	t.Setenv("DOCKET_HOME", t.TempDir())
	box := mailbox.Box{Dir: config.MailboxDir()}
	sp := spool.Spool{Dir: config.SpoolDir()}
	box.Put(mailbox.Delivery{ID: "d1", SessionID: "ses_abcdefgh12345678", Nonce: "n1", Text: "loud"})
	box.Put(mailbox.Delivery{ID: "d2", SessionID: "ses_abcdefgh12345678", Nonce: "n2", Text: "quiet", Quiet: true})
	box.Put(mailbox.Delivery{ID: "d3", SessionID: "claude-session-1234", Nonce: "n3", Text: "not OpenCode's"})
	type call struct {
		id, key string
		wake    bool
	}
	var calls []call
	n := DeliverOpenCode(box, sp, func(id, key, text string, wake bool) error {
		calls = append(calls, call{id, key, wake})
		return nil
	}, "")
	if n != 1 || len(calls) != 2 || box.Pending("ses_abcdefgh12345678") || !box.Pending("claude-session-1234") {
		t.Fatalf("reached %d, calls %+v", n, calls)
	}
	for _, c := range calls {
		if c.wake != (c.key == "d1") {
			t.Fatalf("call %+v: only the loud one wakes the session", c)
		}
	}
	recs := spoolRecords(t, sp)
	if len(recs) != 2 || recs[0].Agent != "opencode" {
		t.Fatalf("receipts %+v", recs)
	}
	// The service is down: the deliveries wait.
	box.Put(mailbox.Delivery{ID: "d4", SessionID: "ses_abcdefgh12345678", Nonce: "n4", Text: "later"})
	DeliverOpenCode(box, sp, func(id, key, text string, wake bool) error { return errSent }, "")
	if !box.Pending("ses_abcdefgh12345678") {
		t.Fatal("lost a delivery the service didn't take")
	}
}

func spoolRecords(t *testing.T, sp spool.Spool) []record.Record {
	t.Helper()
	lines, err := sp.Tail(1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []record.Record
	for _, l := range lines {
		var r record.Record
		if json.Unmarshal(l, &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

var errSent = errFake("service down")

type errFake string

func (e errFake) Error() string { return string(e) }

// Codex drops plain output that looks like JSON, as "[docket …" does.
func TestCodexPromptAndStartGetJSON(t *testing.T) {
	for _, ev := range []string{"UserPromptSubmit", "SessionStart"} {
		t.Setenv("DOCKET_HOME", t.TempDir())
		box := mailbox.Box{Dir: config.MailboxDir()}
		box.Put(mailbox.Delivery{ID: "d1", SessionID: "019b-codex-thread", Nonce: "n1", Text: "[docket dk-1 #n1] ship it"})
		var out bytes.Buffer
		Run(ev, "codex", strings.NewReader(`{"session_id":"019b-codex-thread"}`), &out, &bytes.Buffer{}, func(string) string { return "" })
		var got struct {
			H struct {
				Event   string `json:"hookEventName"`
				Context string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.H.Event != ev || !strings.Contains(got.H.Context, "ship it") {
			t.Fatalf("%s output %q", ev, out.String())
		}
	}
}

func TestCodexQuietAnswerDoesntBlockTheStop(t *testing.T) {
	t.Setenv("DOCKET_HOME", t.TempDir())
	box := mailbox.Box{Dir: config.MailboxDir()}
	box.Put(mailbox.Delivery{ID: "d1", SessionID: "019b-codex-thread", Nonce: "n1", Text: "FYI: done", Quiet: true})
	var out bytes.Buffer
	Run("Stop", "codex", strings.NewReader(`{"session_id":"019b-codex-thread"}`), &out, &bytes.Buffer{}, func(string) string { return "" })
	if out.Len() != 0 || !box.Pending("019b-codex-thread") {
		t.Fatalf("a quiet answer blocked the stop: %q", out.String())
	}
}

// Claude Code's hooks record Claude Code, whatever its environment
// inherited from a Codex or OpenCode that started its tmux server.
func TestClaudeHookIgnoresInheritedAgentVars(t *testing.T) {
	t.Setenv("DOCKET_HOME", t.TempDir())
	old := record.NearestAgent
	record.NearestAgent = func() string { return "" } // as in CI: no agent above the test
	t.Cleanup(func() { record.NearestAgent = old })
	env := map[string]string{"CODEX_THREAD_ID": "019b-codex-thread", "OPENCODE_SESSION_ID": "ses_abcdefgh12345678"}
	Run("SessionStart", "claude", strings.NewReader(`{"session_id":"4f1c2d3e-aaaa-4bbb-8ccc-0123456789ab"}`), &bytes.Buffer{}, &bytes.Buffer{}, func(k string) string { return env[k] })
	recs := spoolRecords(t, spool.Spool{Dir: config.SpoolDir()})
	if len(recs) != 1 || recs[0].Agent != "claude" || recs[0].SessionID != "4f1c2d3e-aaaa-4bbb-8ccc-0123456789ab" {
		t.Fatalf("records %+v", recs)
	}
}

func TestDeliverOpenCodeGoneAndDown(t *testing.T) {
	t.Setenv("DOCKET_HOME", t.TempDir())
	t.Setenv("TMUX_PANE", "%7")
	t.Setenv("DOCKET_LEAD", "lead-x")
	box := mailbox.Box{Dir: config.MailboxDir()}
	sp := spool.Spool{Dir: config.SpoolDir()}
	gone, a, b := "ses_0gonegonegone123", "ses_aaaaaaaa12345678", "ses_bbbbbbbb12345678"
	for _, sid := range []string{gone, a, b} {
		box.Put(mailbox.Delivery{ID: "d-" + sid, SessionID: sid, Nonce: "n" + sid[4:10], Text: "x"})
	}
	// Only the one session put asks for.
	var tried []string
	DeliverOpenCode(box, sp, func(id, key, text string, wake bool) error { tried = append(tried, id); return nil }, a)
	if len(tried) != 1 || tried[0] != a {
		t.Fatalf("tried %v", tried)
	}
	// A deleted session's deliveries are dropped; a service that's down
	// stops the sweep and keeps the rest.
	tried = nil
	DeliverOpenCode(box, sp, func(id, key, text string, wake bool) error {
		tried = append(tried, id)
		if id == gone {
			return sessions.ErrGone
		}
		return errSent
	}, "")
	if box.Pending(gone) || !box.Pending(b) || len(tried) > 2 {
		t.Fatalf("tried %v; gone pending %v, b pending %v", tried, box.Pending(gone), box.Pending(b))
	}
	// Receipts aren't the caller's: no pane, no lead.
	for _, r := range spoolRecords(t, sp) {
		if r.Agent != "opencode" || r.Lead != "" || strings.Contains(string(r.Payload), "%7") || r.Env["TMUX_PANE"] != "" {
			t.Fatalf("receipt %+v", r)
		}
	}
}

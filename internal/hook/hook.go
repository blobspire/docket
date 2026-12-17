// Package hook handles agent CLI hook events on the agent's machine: Claude
// Code's, and Codex's (the same events and payloads, run as
// `docket hook <Event> --agent codex`).
//
// Every event is recorded in the local spool. A few events also do work:
//   - SessionStart: tells the session its id via CLAUDE_ENV_FILE
//   - SessionStart, UserPromptSubmit, PostToolUse, Stop: hand over any answer
//     waiting in the mailbox for this session
//   - Wait (a background Stop hook with asyncRewake): sleeps until an answer
//     arrives for this idle session, then wakes it by exiting 2
//   - for Codex, which keeps no registry docket can read: records the session
//     as running, and whether it is busy, in docket's own registry
//
// Hooks must never break a session, so everything is best effort.
package hook

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"github.com/blobspire/docket/internal/config"
	"github.com/blobspire/docket/internal/mailbox"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/spool"
	"github.com/blobspire/docket/internal/turnstate"
	"github.com/blobspire/docket/internal/usage"
)

const maxInput = 8 << 20

// How long a waiter stays armed. The plugin's hook timeout must be longer.
const defaultWaitMax = 11*time.Hour + 50*time.Minute

type input struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	Cwd            string `json:"cwd"`
	HookEventName  string `json:"hook_event_name"`
	AgentID        string `json:"agent_id"`
	StopHookActive bool   `json:"stop_hook_active"`
	LastMessage    string `json:"last_assistant_message"`
	Source         string `json:"source"`
	Error          string `json:"error"`
}

var sessionIDOK = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// Run handles one hook event of agent ("claude" or "codex") and returns the
// process exit code. Only the Wait event ever returns non-zero (2, to wake
// the session).
func Run(event, agent string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) (int, error) {
	if getenv("DOCKET_INTERNAL") == "1" {
		return 0, nil
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, maxInput))
	if err != nil {
		return 0, err
	}
	var in input
	_ = json.Unmarshal(raw, &in)
	if event == "" {
		event = in.HookEventName
	}
	if event == "" {
		event = "unknown"
	}
	box := mailbox.Box{Dir: config.MailboxDir()}
	sp := spool.Spool{Dir: config.SpoolDir()}
	if !record.AgentOK(agent) {
		agent = "claude"
	}
	// The hook knows which CLI runs it; the environment may not (each
	// CLI's variables reach whatever it starts).
	getenv = withAgent(getenv, agent)
	codex := agent == "codex"
	if codex {
		// `codex exec` runs a one-off job for a script or another agent:
		// not a session for docket to track or reach.
		if in.AgentID == "" && sessions.Headless("codex", in.SessionID) {
			return 0, nil
		}
		track(event, in, getenv)
	}

	switch event {
	case "Wait":
		return wait(in, box, sp, stderr, getenv), nil
	case "PostToolUse":
		// Hot path: runs after every tool call, so record nothing unless an
		// answer is waiting. Never deliver into a subagent's context.
		if in.AgentID == "" && in.SessionID != "" && box.Pending(in.SessionID) {
			deliver(in.SessionID, box, sp, stdout, getenv, "PostToolUse", "post_tool")
		}
		return 0, nil
	}

	r := record.New(event, getenv)
	r.SessionID = in.SessionID
	r.Cwd = in.Cwd
	r.TranscriptPath = in.TranscriptPath
	if event == "StopFailure" && in.AgentID == "" && in.Error == "rate_limit" {
		raw = withLimit(raw, in.TranscriptPath, time.Now())
	}
	if len(raw) > 0 {
		r.Payload = record.CapPayload(raw)
	}
	if err := sp.Append(r); err != nil {
		return 0, err
	}

	switch event {
	case "SessionStart":
		bindSession(in.SessionID, getenv)
		if codex {
			// Codex takes plain output only if it doesn't look like JSON,
			// and every delivery starts with "[docket".
			deliver(in.SessionID, box, sp, stdout, getenv, "SessionStart", "session_start")
		} else {
			deliverPlain(in.SessionID, box, sp, stdout, getenv, "session_start")
		}
	case "UserPromptSubmit":
		if codex {
			deliver(in.SessionID, box, sp, stdout, getenv, "UserPromptSubmit", "prompt")
		} else {
			deliverPlain(in.SessionID, box, sp, stdout, getenv, "prompt")
		}
	case "Stop":
		if in.AgentID != "" || in.SessionID == "" {
			return 0, nil
		}
		// Blocking a stop makes Codex carry on: only for an answer worth
		// a turn (a quiet one rides along with the next).
		if codex && !in.StopHookActive && box.PendingLoud(in.SessionID) {
			deliverBlock(in.SessionID, box, sp, stdout, getenv)
		} else if !codex && box.Pending(in.SessionID) {
			deliver(in.SessionID, box, sp, stdout, getenv, "Stop", "stop")
		}
	}
	return 0, nil
}

// withLimit adds to a StopFailure payload when the usage limit that stopped
// the turn resets, read from the transcript (Claude Code doesn't pass it to
// the hook), so the server knows when to check that the session carried on.
func withLimit(raw []byte, transcript string, now time.Time) []byte {
	lim, ok := usage.LimitFromTranscript(transcript, now)
	if !ok {
		return raw
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return raw
	}
	m["docket_resets_at"], _ = json.Marshal(lim.ResetsAt)
	m["docket_limit"], _ = json.Marshal(lim.Kind)
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

// deliverBlock hands waiting answers to a Codex session as it stops: Codex
// takes no context from a Stop hook, but one that blocks the stop gives its
// reason to the model, which carries on with it.
func deliverBlock(sid string, box mailbox.Box, sp spool.Spool, stdout io.Writer, getenv func(string) string) {
	ds, err := box.Claim(sid)
	if err != nil || len(ds) == 0 {
		return
	}
	out, _ := json.Marshal(map[string]any{"decision": "block", "reason": mailbox.Text(ds)})
	fmt.Fprintln(stdout, string(out))
	receipts(ds, sp, getenv, "stop")
}

// track keeps a Codex session in docket's registry: running from its start,
// busy from a prompt until it stops, gone when it ends.
func track(event string, in input, getenv func(string) string) {
	if in.AgentID != "" || !sessionIDOK.MatchString(in.SessionID) {
		return
	}
	status := ""
	switch event {
	case "SessionStart":
		status = "idle"
		if in.Source == "compact" {
			status = "busy" // mid-turn
		}
	case "Stop":
		status = "idle"
	case "UserPromptSubmit", "PostToolUse":
		status = "busy"
	case "PermissionRequest":
		status = "waiting"
	case "SessionEnd":
		sessions.Unregister(in.SessionID)
		return
	default:
		return
	}
	tmux := ""
	if getenv("TMUX") != "" {
		tmux = getenv("TMUX_PANE")
	}
	sessions.Register("codex", in.SessionID, in.Cwd, status, tmux)
}

// withAgent is getenv with DOCKET_AGENT set, so records name the agent.
func withAgent(getenv func(string) string, agent string) func(string) string {
	return func(k string) string {
		if k == "DOCKET_AGENT" {
			return agent
		}
		return getenv(k)
	}
}

// deliver hands waiting answers to the session as hook additionalContext.
func deliver(sid string, box mailbox.Box, sp spool.Spool, stdout io.Writer, getenv func(string) string, hookEvent, via string) {
	ds, err := box.Claim(sid)
	if err != nil || len(ds) == 0 {
		return
	}
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName":     hookEvent,
		"additionalContext": mailbox.Text(ds),
	}})
	fmt.Fprintln(stdout, string(out))
	receipts(ds, sp, getenv, via)
}

// deliverPlain hands answers over as plain stdout, which SessionStart and
// UserPromptSubmit add to the session's context.
func deliverPlain(sid string, box mailbox.Box, sp spool.Spool, stdout io.Writer, getenv func(string) string, via string) {
	ds, err := box.Claim(sid)
	if err != nil || len(ds) == 0 {
		return
	}
	fmt.Fprintln(stdout, mailbox.Text(ds))
	receipts(ds, sp, getenv, via)
}

func receipts(ds []mailbox.Delivery, sp spool.Spool, getenv func(string) string, via string) {
	for _, d := range ds {
		r := record.New("docket.receipt", getenv)
		r.SessionID = d.SessionID
		r.Payload, _ = json.Marshal(map[string]string{"nonce": d.Nonce, "delivery_id": d.ID, "item_id": d.ItemID, "via": via})
		sp.Append(r)
	}
}

// wait is the background waiter: it keeps an idle session reachable.
func wait(in input, box mailbox.Box, sp spool.Spool, stderr io.Writer, getenv func(string) string) int {
	if in.AgentID != "" {
		return 0
	}
	st, ok := turnstate.For(in.SessionID)
	if !ok {
		return 0
	}
	me := os.Getpid()
	st.SetWaiter(me) // supersedes any older waiter for this session
	parent, _ := strconv.Atoi(getenv("CLAUDE_PID"))
	max := defaultWaitMax
	if d, err := time.ParseDuration(getenv("DOCKET_WAIT_MAX")); err == nil && d > 0 {
		max = d
	}
	poll := time.Second
	if d, err := time.ParseDuration(getenv("DOCKET_WAIT_POLL")); err == nil && d > 0 {
		poll = d
	}
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		if st.Waiter() != me {
			return 0 // a newer turn armed its own waiter
		}
		if parent > 0 && !alive(parent) {
			return 0
		}
		// Quiet deliveries (feedback, notices) never wake an idle session;
		// they ride along with the next loud one or the next turn.
		if box.PendingLoud(in.SessionID) {
			if ds, _ := box.Claim(in.SessionID); len(ds) > 0 {
				fmt.Fprint(stderr, mailbox.Text(ds))
				receipts(ds, sp, getenv, "rewake")
				return 2
			}
		}
		time.Sleep(poll)
	}
	return 0
}

func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// bindSession exports DOCKET_SESSION into the session's environment through
// CLAUDE_ENV_FILE, so `docket ask` run by the agent knows which session filed it.
func bindSession(sessionID string, getenv func(string) string) {
	envFile := getenv("CLAUDE_ENV_FILE")
	if envFile == "" || !sessionIDOK.MatchString(sessionID) {
		return
	}
	f, err := os.OpenFile(envFile, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "export DOCKET_SESSION=%s\n", sessionID)
}

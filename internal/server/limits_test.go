package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/hook"
	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// capTranscript writes a transcript that ends the way Claude Code leaves one
// a usage limit stopped (the error's fields as seen on tealab, 2026-12-16).
func capTranscript(t *testing.T, resets int64) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s1.jsonl")
	line := fmt.Sprintf(`{"isSidechain":false,"type":"assistant","timestamp":"2026-12-16T09:13:33.512Z","quotaLimits":{"status":"rejected","resetsAt":%d,"rateLimitType":"five_hour"},"error":"rate_limit","isApiErrorMessage":true,"apiErrorStatus":429,"message":{"content":[{"type":"text","text":"You've hit your 5-hour limit"}]}}`, resets)
	os.WriteFile(p, []byte(`{"type":"user","message":{"content":"go on"}}`+"\n"+line+"\n"+`{"type":"system","subtype":"turn_duration"}`+"\n"), 0o600)
	return p
}

// runHook runs a hook as Claude Code would, a few milliseconds after the
// last: records made in the same millisecond have no order (their ids are
// ULIDs), and real hooks are never that close.
func runHook(event, agent string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) {
	time.Sleep(3 * time.Millisecond)
	hook.Run(event, agent, stdin, stdout, stderr, getenv)
}

func stopFailure(sid, transcript, msg string, agentID string) string {
	b, _ := json.Marshal(map[string]any{"session_id": sid, "transcript_path": transcript, "hook_event_name": "StopFailure",
		"error": "rate_limit", "last_assistant_message": msg, "agent_id": agentID})
	return string(b)
}

// sessionNow reads a session back.
func sessionNow(t *testing.T, st *store.Store, id string) store.Session {
	t.Helper()
	x, ok, err := st.GetSession(id)
	if err != nil || !ok {
		t.Fatalf("session %s: %v %v", id, ok, err)
	}
	return x
}

func limitDeliveries(t *testing.T, st *store.Store, sid string) []store.Delivery {
	t.Helper()
	var out []store.Delivery
	for _, status := range []string{"pending", "sent", "confirmed", "dropped"} {
		ds, _ := st.Deliveries(status)
		for _, d := range ds {
			if d.SessionID == sid && d.Kind == limitKind {
				out = append(out, d)
			}
		}
	}
	return out
}

// The whole path: the hook reads the reset from the transcript, docket waits
// for it (and Claude Code's own continue), nudges once, the session's hook
// takes the nudge, and a finished turn closes it.
func TestUsageLimitNudgesOnceAfterTheReset(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	agent := getenv(map[string]string{"DOCKET_SESSION": "s1"})
	resets := time.Now().Add(2 * time.Hour).Unix()
	tp := capTranscript(t, resets)
	runHook("SessionStart", "claude", strings.NewReader(`{"session_id":"s1","cwd":"/w/site","source":"startup"}`), io.Discard, io.Discard, agent)
	runHook("UserPromptSubmit", "claude", strings.NewReader(`{"session_id":"s1","prompt":"build it"}`), io.Discard, io.Discard, agent)
	runHook("StopFailure", "claude", strings.NewReader(stopFailure("s1", tp, "You've hit your 5-hour limit · resets 4:30am (America/New_York)", "")), io.Discard, io.Discard, agent)
	e.cycle()

	x := sessionNow(t, st, "s1")
	if x.LimitHitAt == 0 || x.LimitResetsAt != resets || x.LimitKind != "five_hour" || x.State != "waiting" {
		t.Fatalf("after the stop: %+v", x)
	}
	// Before the reset, and in the minutes after it that Claude Code gets
	// to carry on by itself: nothing.
	for _, at := range []time.Time{time.Now(), time.Unix(resets, 0).Add(4 * time.Minute)} {
		e.s.watchLimits(at)
	}
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 0 {
		t.Fatalf("nudged too early: %+v", ds)
	}
	rec := httptest.NewRecorder()
	e.s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/health", nil))
	if body := rec.Body.String(); !strings.Contains(body, "Stopped at a usage limit") || !strings.Contains(body, "Waiting for the reset") || !strings.Contains(body, "5-hour") {
		t.Fatalf("health page doesn't show it:\n%s", body)
	}

	// Five minutes after the reset: one nudge, however often docket looks.
	after := time.Unix(resets, 0).Add(6 * time.Minute)
	e.s.watchLimits(after)
	e.s.watchLimits(after.Add(time.Minute))
	e.s.deliverAll(e.ctx)
	ds := limitDeliveries(t, st, "s1")
	if len(ds) != 1 || ds[0].Status != "sent" {
		t.Fatalf("deliveries = %+v", ds)
	}
	if x := sessionNow(t, st, "s1"); x.LimitNudges != 1 {
		t.Fatalf("nudges = %d", x.LimitNudges)
	}
	// The session's hook hands it over, as it would an answer.
	var out bytes.Buffer
	runHook("PostToolUse", "claude", strings.NewReader(`{"session_id":"s1"}`), &out, io.Discard, agent)
	for _, want := range []string{"[docket #", "Your last turn stopped at your Claude 5-hour usage limit", "continue from where you left off", "not a new request from Cole"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("delivered %q, missing %q", out.String(), want)
		}
	}
	e.cycle()
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 1 || ds[0].Status != "confirmed" {
		t.Fatalf("not confirmed: %+v", ds)
	}
	// Took it, and is busy carrying on: no second nudge, even hours later.
	st.PatchSession("s1", store.SessionPatch{State: store.Str("busy")})
	e.s.watchLimits(after.Add(3 * time.Hour))
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 1 {
		t.Fatalf("nudged a busy session again: %+v", ds)
	}
	// Its turn finishes: nothing holds it up any more.
	runHook("Stop", "claude", strings.NewReader(`{"session_id":"s1","last_assistant_message":"Carried on."}`), io.Discard, io.Discard, agent)
	e.cycle()
	if x := sessionNow(t, st, "s1"); x.LimitHitAt != 0 || x.LimitNudges != 0 {
		t.Fatalf("still marked stopped: %+v", x)
	}
	if v := e.s.LimitedSessions(); len(v) != 0 {
		t.Fatalf("limited = %+v", v)
	}
	if a := active(t, st); len(a) != 0 {
		t.Fatalf("items = %+v", a)
	}
}

// Claude Code's own continue, a minute after the reset, is a prompt: docket
// then has nothing to do.
func TestUsageLimitClaudeCodesOwnContinue(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	agent := getenv(map[string]string{"DOCKET_SESSION": "s1"})
	resets := time.Now().Add(time.Hour).Unix()
	runHook("SessionStart", "claude", strings.NewReader(`{"session_id":"s1","cwd":"/w/site","source":"startup"}`), io.Discard, io.Discard, agent)
	runHook("StopFailure", "claude", strings.NewReader(stopFailure("s1", capTranscript(t, resets), "", "")), io.Discard, io.Discard, agent)
	e.cycle()
	// A prompt while the limit still holds (a task notification) isn't
	// carrying on: Claude Code holds it without a turn.
	runHook("UserPromptSubmit", "claude", strings.NewReader(`{"session_id":"s1","prompt":"<task-notification>done</task-notification>"}`), io.Discard, io.Discard, agent)
	e.cycle()
	if x := sessionNow(t, st, "s1"); x.LimitHitAt == 0 {
		t.Fatal("a prompt before the reset cleared the limit")
	}
	// The reset passes (moved back, as if it had), and Claude Code queues its own continue.
	st.PatchSession("s1", store.SessionPatch{LimitResetsAt: store.Int(time.Now().Add(-time.Minute).Unix())})
	runHook("UserPromptSubmit", "claude", strings.NewReader(`{"session_id":"s1","prompt":"I hit my usage limit while you were working, but it has reset now. Please continue from where you left off."}`), io.Discard, io.Discard, agent)
	e.cycle()
	if x := sessionNow(t, st, "s1"); x.LimitHitAt != 0 {
		t.Fatalf("still marked stopped after a prompt past the reset: %+v", x)
	}
	e.s.watchLimits(time.Now().Add(time.Hour))
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 0 {
		t.Fatalf("nudged a session that carried on: %+v", ds)
	}
}

// A subagent's limit isn't its session's: the main thread carries on, and a
// limit that stops it too comes with its own StopFailure.
func TestUsageLimitOfASubagent(t *testing.T) {
	e := newEnv(t, "")
	agent := getenv(map[string]string{"DOCKET_SESSION": "s1"})
	runHook("SessionStart", "claude", strings.NewReader(`{"session_id":"s1","cwd":"/w/site","source":"startup"}`), io.Discard, io.Discard, agent)
	runHook("UserPromptSubmit", "claude", strings.NewReader(`{"session_id":"s1","prompt":"go"}`), io.Discard, io.Discard, agent)
	runHook("StopFailure", "claude", strings.NewReader(stopFailure("s1", capTranscript(t, time.Now().Add(time.Hour).Unix()), "You've hit your 5-hour limit", "a23704aa8e48dfdb1")), io.Discard, io.Discard, agent)
	e.cycle()
	if x := sessionNow(t, e.s.st, "s1"); x.LimitHitAt != 0 || x.State != "busy" {
		t.Fatalf("a subagent's failure changed its session: %+v", x)
	}
}

// Without the transcript's reset, docket reads the one in Claude Code's
// message; failing that it tries an hour after the stop.
func TestUsageLimitResetFromTheMessage(t *testing.T) {
	if _, err := time.LoadLocation("America/New_York"); err != nil {
		t.Skip("no tz database here")
	}
	e := newEnv(t, "")
	st := e.s.st
	agent := getenv(map[string]string{"DOCKET_SESSION": "s1"})
	runHook("SessionStart", "claude", strings.NewReader(`{"session_id":"s1","cwd":"/w/site","source":"startup"}`), io.Discard, io.Discard, agent)
	runHook("StopFailure", "claude", strings.NewReader(stopFailure("s1", "/nonexistent.jsonl", "You've hit your 5-hour limit · resets 4:30am (America/New_York)", "")), io.Discard, io.Discard, agent)
	e.cycle()
	x := sessionNow(t, st, "s1")
	ny, _ := time.LoadLocation("America/New_York")
	if r := time.Unix(x.LimitResetsAt, 0).In(ny); x.LimitResetsAt <= x.LimitHitAt || r.Hour() != 4 || r.Minute() != 30 || x.LimitResetsAt-x.LimitHitAt > 86400 {
		t.Fatalf("reset from the message = %v (stopped %v)", r, time.Unix(x.LimitHitAt, 0))
	}

	runHook("SessionStart", "claude", strings.NewReader(`{"session_id":"s2","cwd":"/w/site","source":"startup"}`), io.Discard, io.Discard, getenv(map[string]string{"DOCKET_SESSION": "s2"}))
	runHook("StopFailure", "claude", strings.NewReader(stopFailure("s2", "", "API Error: rate limited", "")), io.Discard, io.Discard, getenv(map[string]string{"DOCKET_SESSION": "s2"}))
	e.cycle()
	y := sessionNow(t, st, "s2")
	if y.LimitHitAt == 0 || y.LimitResetsAt != 0 {
		t.Fatalf("unknown reset: %+v", y)
	}
	hit := time.Unix(y.LimitHitAt, 0)
	e.s.watchLimits(hit.Add(50 * time.Minute))
	if ds := limitDeliveries(t, st, "s2"); len(ds) != 0 {
		t.Fatal("nudged within the hour")
	}
	e.s.watchLimits(hit.Add(61 * time.Minute))
	ds := limitDeliveries(t, st, "s2")
	if len(ds) != 1 || !strings.Contains(ds[0].Text, "It has probably reset by now") {
		t.Fatalf("deliveries = %+v", ds)
	}
}

// A limit that stops the session again after every nudge, naming no reset,
// gets three nudges an hour apart at least, then becomes one item for the
// human, which closes once the session finishes a turn.
func TestUsageLimitGivesUpAfterThreeNudges(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	agent := getenv(map[string]string{"DOCKET_SESSION": "s1"})
	runHook("SessionStart", "claude", strings.NewReader(`{"session_id":"s1","cwd":"/w/site","source":"startup"}`), io.Discard, io.Discard, agent)
	st.PatchSession("s1", store.SessionPatch{Name: store.Str("arc-sweep")})
	// docket's clock runs ahead of the records': each stop is dated at
	// `at` (well after every nudge so far), with no reset known.
	at := time.Now().Add(time.Hour)
	for i := 1; i <= 4; i++ {
		e.send(t, record.Record{Event: "StopFailure", SessionID: "s1", Payload: json.RawMessage(`{"session_id":"s1","error":"rate_limit","last_assistant_message":"API Error: rate limited"}`)}, ingest.Options{})
		st.DB.Exec(`UPDATE sessions SET limit_hit_at=? WHERE id='s1'`, at.Unix())
		if x := sessionNow(t, st, "s1"); x.LimitResetsAt != 0 || x.LimitNudges != int64(i-1) {
			t.Fatalf("round %d: %+v", i, x)
		}
		e.s.watchLimits(at.Add(59 * time.Minute))
		if ds := limitDeliveries(t, st, "s1"); len(ds) != i-1 {
			t.Fatalf("round %d: nudged within the hour of an unknown reset", i)
		}
		e.s.watchLimits(at.Add(61 * time.Minute))
		ds := limitDeliveries(t, st, "s1")
		if i == 4 {
			if len(ds) != 3 {
				t.Fatalf("a fourth nudge: %d", len(ds))
			}
			break
		}
		if len(ds) != i {
			t.Fatalf("round %d: %d nudges", i, len(ds))
		}
		// Took it at once, and was stopped again.
		st.DB.Exec(`UPDATE deliveries SET status='confirmed', confirmed_at=? WHERE session_id='s1'`, at.Add(61*time.Minute).Unix())
		e.s.watchLimits(at.Add(90 * time.Minute))
		if ds := limitDeliveries(t, st, "s1"); len(ds) != i {
			t.Fatalf("round %d: nudged again within the hour", i)
		}
		at = at.Add(2 * time.Hour)
	}
	a := active(t, st)
	if len(a) != 1 || !strings.Contains(a[0].Title, "arc-sweep") || !strings.Contains(a[0].Title, "still stopped after its usage limit reset") || a[0].Urgency != "soon" || a[0].SessionID != "s1" {
		t.Fatalf("items = %+v", a)
	}
	if !strings.Contains(a[0].Body, "nudged it 3 times") {
		t.Fatalf("body = %q", a[0].Body)
	}
	e.s.watchLimits(at.Add(3 * time.Hour))
	if b := active(t, st); len(b) != 1 || b[0].MentionCount != 1 {
		t.Fatalf("re-checks piled up: %+v", b)
	}
	runHook("Stop", "claude", strings.NewReader(`{"session_id":"s1","last_assistant_message":"Done."}`), io.Discard, io.Discard, agent)
	e.cycle()
	e.s.watchLimits(at.Add(4 * time.Hour))
	if a := active(t, st); len(a) != 0 {
		t.Fatalf("still open after a finished turn: %+v", a)
	}
}

// A nudge that worked doesn't count against the session: one that takes
// each nudge and works on for hours, in one long turn, until the next
// window's limit stops it, gets a nudge every window, and no item.
func TestUsageLimitNudgesThatWorkedDontCount(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	st.PatchSession("s1", store.SessionPatch{Machine: store.Str("box"), Cwd: store.Str("/w/site"), State: store.Str("idle"), HasPlugin: store.Bool(true)})
	base := time.Now().Add(time.Hour)
	for i := 0; i < 5; i++ {
		resets := base.Add(time.Duration(i) * 5 * time.Hour)
		e.send(t, record.Record{Event: "StopFailure", SessionID: "s1", Payload: json.RawMessage(fmt.Sprintf(`{"session_id":"s1","error":"rate_limit","docket_resets_at":%d,"docket_limit":"five_hour"}`, resets.Unix()))}, ingest.Options{})
		st.DB.Exec(`UPDATE sessions SET limit_hit_at=? WHERE id='s1'`, resets.Add(-time.Hour).Unix()) // stopped an hour before its reset
		e.s.watchLimits(resets.Add(6 * time.Minute))
		if ds := limitDeliveries(t, st, "s1"); len(ds) != i+1 {
			v := e.s.limitStatus(sessionNow(t, st, "s1"), resets.Add(6*time.Minute))
			t.Fatalf("window %d: %d nudges (%s)", i+1, len(ds), v.Status)
		}
		// The nudge's turn starts (its prompt clears the stop) and runs on.
		st.DB.Exec(`UPDATE deliveries SET status='confirmed', confirmed_at=? WHERE session_id='s1'`, resets.Add(7*time.Minute).Unix())
		st.PatchSession("s1", store.SessionPatch{LimitHitAt: store.Int(0), State: store.Str("busy")})
	}
	if a := active(t, st); len(a) != 0 {
		t.Fatalf("items = %+v", a)
	}
}

// A session ended without a SessionEnd (a reboot, the registry taking it
// for gone) and resumed keeps its stopped work, but whoever resumed it gets
// an hour to type before docket nudges. /clear drops the stop; compacting
// mid-turn changes nothing.
func TestUsageLimitResumedSession(t *testing.T) {
	now := time.Now()
	stopped := func(e *env, id string) {
		e.s.st.PatchSession(id, store.SessionPatch{Machine: store.Str("box"), Cwd: store.Str("/w/site"), HasPlugin: store.Bool(true), State: store.Str("ended"),
			LimitHitAt: store.Int(now.Add(-3 * time.Hour).Unix()), LimitResetsAt: store.Int(now.Add(-2 * time.Hour).Unix()), LimitKind: store.Str("five_hour")})
	}
	start := func(e *env, id, source string) {
		runHook("SessionStart", "claude", strings.NewReader(`{"session_id":"`+id+`","cwd":"/w/site","source":"`+source+`"}`), io.Discard, io.Discard, getenv(map[string]string{"DOCKET_SESSION": id}))
		e.cycle()
	}

	e := newEnv(t, "")
	stopped(e, "s1")
	start(e, "s1", "resume")
	e.s.watchLimits(now.Add(5 * time.Minute))
	if ds := limitDeliveries(t, e.s.st, "s1"); len(ds) != 0 {
		t.Fatalf("nudged a session just resumed: %+v", ds)
	}
	e.s.watchLimits(now.Add(61 * time.Minute))
	if ds := limitDeliveries(t, e.s.st, "s1"); len(ds) != 1 {
		t.Fatal("a resumed session left stopped for an hour wasn't nudged")
	}

	e = newEnv(t, "")
	stopped(e, "s2")
	start(e, "s2", "resume")
	runHook("UserPromptSubmit", "claude", strings.NewReader(`{"session_id":"s2","prompt":"now the other thing"}`), io.Discard, io.Discard, getenv(map[string]string{"DOCKET_SESSION": "s2"}))
	e.cycle()
	e.s.watchLimits(now.Add(61 * time.Minute))
	if ds := limitDeliveries(t, e.s.st, "s2"); len(ds) != 0 || sessionNow(t, e.s.st, "s2").LimitHitAt != 0 {
		t.Fatal("nudged a resumed session someone typed into")
	}

	e = newEnv(t, "")
	stopped(e, "s3")
	start(e, "s3", "clear")
	if x := sessionNow(t, e.s.st, "s3"); x.LimitHitAt != 0 {
		t.Fatal("/clear kept the stop")
	}

	e = newEnv(t, "")
	stopped(e, "s4")
	e.s.st.PatchSession("s4", store.SessionPatch{State: store.Str("waiting")})
	start(e, "s4", "compact")
	e.s.watchLimits(now.Add(time.Minute))
	if ds := limitDeliveries(t, e.s.st, "s4"); len(ds) != 1 {
		t.Fatal("compacting put off the nudge")
	}
}

// A nudge made while the session's records were late goes nowhere once
// they show it carried on.
func TestUsageLimitStaleNudgeIsWithdrawn(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	agent := getenv(map[string]string{"DOCKET_SESSION": "s1"})
	resets := time.Now().Add(time.Hour).Unix()
	runHook("SessionStart", "claude", strings.NewReader(`{"session_id":"s1","cwd":"/w/site","source":"startup"}`), io.Discard, io.Discard, agent)
	runHook("StopFailure", "claude", strings.NewReader(stopFailure("s1", capTranscript(t, resets), "", "")), io.Discard, io.Discard, agent)
	e.cycle()
	e.s.watchLimits(time.Unix(resets, 0).Add(6 * time.Minute)) // queued...
	runHook("Stop", "claude", strings.NewReader(`{"session_id":"s1","last_assistant_message":"Carried on."}`), io.Discard, io.Discard, agent)
	e.cycle() // ...and the records that it carried on came first
	ds := limitDeliveries(t, st, "s1")
	if len(ds) != 1 || ds[0].Status != "dropped" || !strings.Contains(ds[0].Error, "carried on") {
		t.Fatalf("deliveries = %+v", ds)
	}
}

// A laptop asleep through the reset: the sync that shows its session
// moving again isn't handed the nudge, and the next one drops it.
func TestUsageLimitLaptopSync(t *testing.T) {
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "laptop"
mode = "push"
`)
	st := e.s.st
	resets := time.Now().Add(-time.Hour)
	st.PatchSession("s1", store.SessionPatch{Machine: store.Str("laptop"), Cwd: store.Str("/w/site"), HasPlugin: store.Bool(true), State: store.Str("waiting"),
		LimitHitAt: store.Int(resets.Add(-time.Hour).Unix()), LimitResetsAt: store.Int(resets.Unix()), LimitKind: store.Str("five_hour")})
	st.PatchSession("s2", store.SessionPatch{Machine: store.Str("laptop"), Cwd: store.Str("/w/other"), HasPlugin: store.Bool(true), State: store.Str("waiting"),
		LimitHitAt: store.Int(resets.Add(-time.Hour).Unix()), LimitResetsAt: store.Int(resets.Unix()), LimitKind: store.Str("five_hour")})
	e.s.watchLimits(time.Now())
	if n := len(limitDeliveries(t, st, "s1")) + len(limitDeliveries(t, st, "s2")); n != 2 {
		t.Fatalf("%d nudges", n)
	}
	// It wakes, and Cole types into s1. s2 sits stopped.
	b, _ := json.Marshal(map[string]any{"v": 1, "id": "01M0000000000000000000000A", "ts": time.Now().UTC().Format(time.RFC3339Nano), "machine": "laptop", "event": "UserPromptSubmit", "session_id": "s1",
		"payload": map[string]any{"session_id": "s1", "prompt": "now do the next part"}})
	export := string(b) + "\n" + `{"_cursor":"seg-1.jsonl:1","_more":false}` + "\n"
	reply, err := e.s.Receive("laptop", strings.NewReader(export), nil, Hashes{Rules: "-", Context: "-"})
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Deliveries) != 1 || reply.Deliveries[0].SessionID != "s2" {
		t.Fatalf("handed out %+v", reply.Deliveries)
	}
	if _, err := ingest.Process(st, 100); err != nil {
		t.Fatal(err)
	}
	reply, _ = e.s.Receive("laptop", strings.NewReader(`{"_cursor":"seg-1.jsonl:1","_more":false}`+"\n"), nil, Hashes{Rules: "-", Context: "-"})
	if len(reply.Deliveries) != 0 {
		t.Fatalf("handed out %+v", reply.Deliveries)
	}
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 1 || ds[0].Status != "dropped" {
		t.Fatalf("s1's nudge: %+v", ds)
	}
}

// A nudge docket gave up on (its machine down for an hour) is tried again
// once the hour is up; only the third that fails becomes an item.
func TestUsageLimitDroppedNudgeTriedAgain(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	now := time.Now()
	st.PatchSession("s1", store.SessionPatch{Machine: store.Str("box"), Cwd: store.Str("/w/site"), State: store.Str("waiting"), HasPlugin: store.Bool(true),
		LimitHitAt: store.Int(now.Add(-2 * time.Hour).Unix()), LimitResetsAt: store.Int(now.Add(-time.Hour).Unix()), LimitKind: store.Str("five_hour")})
	for i := 1; i <= 3; i++ {
		e.s.watchLimits(now)
		ds := limitDeliveries(t, st, "s1")
		if len(ds) != i {
			t.Fatalf("round %d: %d nudges", i, len(ds))
		}
		if a := active(t, st); len(a) != 0 {
			t.Fatalf("round %d: item while docket still tries: %+v", i, a)
		}
		// Every try failed for over an hour: the deliverer gives up.
		st.DB.Exec(`UPDATE deliveries SET attempts=6, created_at=?, error='ssh: no route to host' WHERE session_id='s1' AND status='pending'`, now.Add(-2*time.Hour).Unix())
		e.s.deliverAll(e.ctx)
		if d := limitDeliveries(t, st, "s1"); d[len(d)-1].Status != "dropped" || !strings.Contains(d[len(d)-1].Error, "gave up") {
			t.Fatalf("round %d: %+v", i, d[len(d)-1])
		}
		st.DB.Exec(`UPDATE sessions SET limit_nudged_at=? WHERE id='s1'`, now.Add(-61*time.Minute).Unix())
	}
	e.s.watchLimits(now)
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 3 {
		t.Fatalf("a fourth try: %d", len(ds))
	}
	if a := active(t, st); len(a) != 1 || !strings.Contains(a[0].Body, "nudged it 3 times") {
		t.Fatalf("items = %+v", a)
	}
}

// Claude Code saying the session is busy means it's working: docket gives
// the turn an hour past the due time before nudging.
func TestUsageLimitBusySessionWaits(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	now := time.Now()
	st.PatchSession("s1", store.SessionPatch{Machine: store.Str("box"), Cwd: store.Str("/w/site"), State: store.Str("busy"), HasPlugin: store.Bool(true),
		LimitHitAt: store.Int(now.Add(-70 * time.Minute).Unix()), LimitKind: store.Str("five_hour")}) // reset unknown: due 10 minutes ago
	e.s.watchLimits(now)
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 0 {
		t.Fatal("nudged a busy session")
	}
	if v := e.s.limitStatus(sessionNow(t, st, "s1"), now); !strings.Contains(v.Status, "busy") {
		t.Fatalf("status %q", v.Status)
	}
	e.s.watchLimits(now.Add(51 * time.Minute))
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 1 {
		t.Fatal("a session busy for an hour past due was never nudged")
	}
}

// Whatever a machine's records say, a session gets at most one nudge every
// half hour, and a reset more than eight days off isn't believed.
func TestUsageLimitNudgeRateAndResetBounds(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	st.PatchSession("s1", store.SessionPatch{Machine: store.Str("box"), Cwd: store.Str("/w/site"), State: store.Str("idle"), HasPlugin: store.Bool(true)})
	start := time.Now()
	for m := 0; m < 60; m++ {
		at := start.Add(time.Duration(m) * time.Minute)
		// Each minute: a finished turn, then a stop resetting a second later.
		st.PatchSession("s1", store.SessionPatch{LimitNudges: store.Int(0), LimitHitAt: store.Int(at.Unix()), LimitResetsAt: store.Int(at.Unix() + 1)})
		e.s.watchLimits(at.Add(10 * time.Minute))
	}
	if ds := limitDeliveries(t, st, "s1"); len(ds) > 2 {
		t.Fatalf("%d nudges in an hour", len(ds))
	}
	for _, r := range []string{"9223372036854775807", "-5", fmt.Sprint(time.Now().Add(9 * 24 * time.Hour).Unix())} {
		e.send(t, record.Record{Event: "StopFailure", SessionID: "s2", Payload: json.RawMessage(`{"session_id":"s2","error":"rate_limit","docket_resets_at":` + r + `}`)}, ingest.Options{})
		if x := sessionNow(t, st, "s2"); x.LimitHitAt == 0 || x.LimitResetsAt != 0 {
			t.Fatalf("reset %s: %+v", r, x)
		}
	}
}

// Only Claude Code sessions are nudged.
func TestUsageLimitOnlyClaudeCode(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	now := time.Now()
	st.PatchSession("c1", store.SessionPatch{Machine: store.Str("box"), Cwd: store.Str("/w/site"), State: store.Str("idle"), HasPlugin: store.Bool(true), Agent: store.Str("codex"),
		LimitHitAt: store.Int(now.Add(-2 * time.Hour).Unix()), LimitResetsAt: store.Int(now.Add(-time.Hour).Unix())})
	e.s.watchLimits(now)
	if ds := limitDeliveries(t, st, "c1"); len(ds) != 0 {
		t.Fatalf("nudged a Codex session: %+v", ds)
	}
}

// A limit that stops the session again with a reset after the last nudge
// (it carried on, and ran into the next window) gets its nudge at that
// reset, or half an hour after the last one if that's later.
func TestUsageLimitAgainSoonAfterANudge(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	now := time.Now()
	st.PatchSession("s1", store.SessionPatch{Machine: store.Str("box"), Cwd: store.Str("/w/site"), State: store.Str("waiting"), HasPlugin: store.Bool(true),
		LimitHitAt: store.Int(now.Add(-10 * time.Minute).Unix()), LimitResetsAt: store.Int(now.Add(-6 * time.Minute).Unix()), LimitKind: store.Str("five_hour"),
		LimitNudgedAt: store.Int(now.Add(-20 * time.Minute).Unix())})
	e.s.watchLimits(now)
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 0 {
		t.Fatalf("nudged within half an hour of the last: %+v", ds)
	}
	e.s.watchLimits(now.Add(11 * time.Minute))
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 1 {
		t.Fatalf("a fresh reset after the last nudge waited for the hour: %+v", ds)
	}
}

// A nudge the session's machine took but the session never did (no hook
// waiting in it, no tmux pane) becomes an item after half an hour.
func TestUsageLimitNudgeThatDoesntLand(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	agent := getenv(map[string]string{"DOCKET_SESSION": "s1"})
	resets := time.Now().Add(time.Hour).Unix()
	runHook("SessionStart", "claude", strings.NewReader(`{"session_id":"s1","cwd":"/w/site","source":"startup"}`), io.Discard, io.Discard, agent)
	runHook("StopFailure", "claude", strings.NewReader(stopFailure("s1", capTranscript(t, resets), "", "")), io.Discard, io.Discard, agent)
	e.cycle()
	after := time.Unix(resets, 0).Add(6 * time.Minute)
	e.s.watchLimits(after)
	e.s.deliverAll(e.ctx)
	ds := limitDeliveries(t, st, "s1")
	if len(ds) != 1 || ds[0].Status != "sent" {
		t.Fatalf("deliveries = %+v", ds)
	}
	st.DB.Exec(`UPDATE deliveries SET sent_at=? WHERE id=?`, after.Unix(), ds[0].ID)
	e.s.watchLimits(after.Add(20 * time.Minute))
	if a := active(t, st); len(a) != 0 {
		t.Fatalf("alerted too soon: %+v", a)
	}
	e.s.watchLimits(after.Add(31 * time.Minute))
	a := active(t, st)
	if len(a) != 1 || !strings.Contains(a[0].Body, "no tmux pane") {
		t.Fatalf("items = %+v", a)
	}
	// It ends: the item closes, and the nudge is never resumed for.
	runHook("SessionEnd", "claude", strings.NewReader(`{"session_id":"s1","reason":"other"}`), io.Discard, io.Discard, agent)
	e.cycle()
	e.s.watchLimits(after.Add(40 * time.Minute))
	if a := active(t, st); len(a) != 0 {
		t.Fatalf("still open after the session ended: %+v", a)
	}
}

// An ended session isn't resumed for a nudge, and [limits] turns nudging off.
func TestUsageLimitEndedSessionsAndTheSwitch(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	agent := getenv(map[string]string{"DOCKET_SESSION": "s1"})
	resets := time.Now().Add(time.Hour).Unix()
	runHook("SessionStart", "claude", strings.NewReader(`{"session_id":"s1","cwd":"/w/site","source":"startup"}`), io.Discard, io.Discard, agent)
	runHook("StopFailure", "claude", strings.NewReader(stopFailure("s1", capTranscript(t, resets), "", "")), io.Discard, io.Discard, agent)
	e.cycle()
	e.s.watchLimits(time.Unix(resets, 0).Add(10 * time.Minute)) // queued...
	st.PatchSession("s1", store.SessionPatch{State: store.Str("ended")})
	e.s.deliverAll(e.ctx) // ...but it ended first
	ds := limitDeliveries(t, st, "s1")
	if len(ds) != 1 || ds[0].Status != "dropped" {
		t.Fatalf("deliveries = %+v", ds)
	}
	if v := e.s.LimitedSessions(); len(v) != 0 {
		t.Fatalf("an ended session listed as stopped: %+v", v)
	}

	off := newEnv(t, `person = "Cole"
[limits]
continue = false
[[machine]]
name = "box"
mode = "local"
`)
	runHook("SessionStart", "claude", strings.NewReader(`{"session_id":"s9","cwd":"/w/site","source":"startup"}`), io.Discard, io.Discard, getenv(map[string]string{"DOCKET_SESSION": "s9"}))
	runHook("StopFailure", "claude", strings.NewReader(stopFailure("s9", capTranscript(t, resets), "", "")), io.Discard, io.Discard, getenv(map[string]string{"DOCKET_SESSION": "s9"}))
	off.cycle()
	off.s.watchLimits(time.Unix(resets, 0).Add(10 * time.Hour))
	if ds := limitDeliveries(t, off.s.st, "s9"); len(ds) != 0 {
		t.Fatalf("nudged with continue = false: %+v", ds)
	}
	if v := off.s.LimitedSessions(); len(v) != 1 || !strings.Contains(v[0].Status, "continue = false") {
		t.Fatalf("limited = %+v", v)
	}
	if a := active(t, off.s.st); len(a) != 0 {
		t.Fatalf("items with continue = false: %+v", a)
	}
}

func TestLimitsConfig(t *testing.T) {
	dir := t.TempDir()
	for text, ok := range map[string]bool{"": true, "[limits]\nwait = \"0s\"\n": true, "[limits]\nwait = \"90m\"\n": true, "[limits]\nwait = \"3h\"\n": false, "[limits]\nwait = \"soon\"\n": false, "[limits]\nwait = \"-1m\"\n": false} {
		p := filepath.Join(dir, "docket.toml")
		os.WriteFile(p, []byte("data_dir = \""+dir+"\"\n"+text), 0o600)
		c, err := LoadConfig(p)
		if (err == nil) != ok {
			t.Errorf("%q: err = %v", text, err)
		}
		if err == nil && text == "" && c.Limits.after() != 5*time.Minute {
			t.Errorf("default wait = %v", c.Limits.after())
		}
	}
}

// A backlog synced in pages: no nudge goes out while pages are still to
// come, or while an earlier page's records aren't ingested yet.
func TestUsageLimitLaptopSyncPages(t *testing.T) {
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "laptop"
mode = "push"
`)
	st := e.s.st
	resets := time.Now().Add(-time.Hour)
	for _, id := range []string{"s1", "s2"} {
		st.PatchSession(id, store.SessionPatch{Machine: store.Str("laptop"), Cwd: store.Str("/w/" + id), HasPlugin: store.Bool(true), State: store.Str("waiting"),
			LimitHitAt: store.Int(resets.Add(-time.Hour).Unix()), LimitResetsAt: store.Int(resets.Unix()), LimitKind: store.Str("five_hour")})
	}
	e.s.watchLimits(time.Now())
	rec := func(id, sid, event string, payload map[string]any) string {
		b, _ := json.Marshal(map[string]any{"v": 1, "id": id, "ts": time.Now().UTC().Format(time.RFC3339Nano), "machine": "laptop", "event": event, "session_id": sid, "payload": payload})
		return string(b) + "\n"
	}
	sync := func(body string, more bool) []string {
		t.Helper()
		tr, _ := json.Marshal(map[string]any{"_cursor": "seg-1.jsonl:1", "_more": more})
		reply, err := e.s.Receive("laptop", strings.NewReader(body+string(tr)+"\n"), nil, Hashes{Rules: "-", Context: "-"})
		if err != nil {
			t.Fatal(err)
		}
		var to []string
		for _, d := range reply.Deliveries {
			to = append(to, d.SessionID)
		}
		return to
	}
	// Page 1 of 2 has s1 carrying on (Cole typed); nothing goes out yet.
	if to := sync(rec("01M0000000000000000000000A", "s1", "UserPromptSubmit", map[string]any{"session_id": "s1", "prompt": "next part"}), true); len(to) != 0 {
		t.Fatalf("handed out %v with more pages to come", to)
	}
	// Page 2 comes before page 1 is ingested: s2's goes, s1's waits.
	if to := sync(rec("01M0000000000000000000000B", "s3", "Notification", map[string]any{"session_id": "s3"}), false); len(to) != 1 || to[0] != "s2" {
		t.Fatalf("handed out %v", to)
	}
	if _, err := ingest.Process(st, 100); err != nil {
		t.Fatal(err)
	}
	if to := sync("", false); len(to) != 0 {
		t.Fatalf("handed out %v", to)
	}
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 1 || ds[0].Status != "dropped" {
		t.Fatalf("s1's nudge: %+v", ds)
	}
}

// A nudge made for one stop doesn't go out once the session has carried on
// and been stopped by a later limit: it's that stop's turn, with its own
// reset.
func TestUsageLimitNudgeForAnEarlierStop(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	agent := getenv(map[string]string{"DOCKET_SESSION": "s1"})
	now := time.Now()
	runHook("SessionStart", "claude", strings.NewReader(`{"session_id":"s1","cwd":"/w/site","source":"startup"}`), io.Discard, io.Discard, agent)
	e.cycle()
	st.PatchSession("s1", store.SessionPatch{State: store.Str("waiting"), LimitHitAt: store.Int(now.Add(-2 * time.Hour).Unix()),
		LimitResetsAt: store.Int(now.Add(-time.Hour).Unix()), LimitKind: store.Str("five_hour")})
	e.s.watchLimits(now) // queued, then the records come in: it carried on, and a new limit stopped it
	runHook("Stop", "claude", strings.NewReader(`{"session_id":"s1","last_assistant_message":"Carried on."}`), io.Discard, io.Discard, agent)
	runHook("StopFailure", "claude", strings.NewReader(stopFailure("s1", capTranscript(t, now.Add(3*time.Hour).Unix()), "", "")), io.Discard, io.Discard, agent)
	st.DB.Exec(`UPDATE events SET ts=? WHERE event='StopFailure'`, now.Add(-time.Minute).UTC().Format(time.RFC3339Nano)) // dated before the nudge
	e.cycle()
	ds := limitDeliveries(t, st, "s1")
	if len(ds) != 1 || ds[0].Status != "dropped" || !strings.Contains(ds[0].Error, "earlier stop") {
		t.Fatalf("deliveries = %+v", ds)
	}
	if v := e.s.limitStatus(sessionNow(t, st, "s1"), now.Add(time.Minute)); !strings.Contains(v.Status, "Waiting for the reset") {
		t.Fatalf("status %q", v.Status)
	}
}

// A stop with no reset known, an hour or more after docket's last nudge,
// shows the nudge worked: the count starts again. One right after it
// doesn't.
func TestUsageLimitUnknownResetAfterWork(t *testing.T) {
	for _, tc := range []struct {
		ago   time.Duration
		nudge bool
	}{{2 * time.Hour, true}, {40 * time.Minute, false}, {10 * time.Minute, false}} {
		e := newEnv(t, "")
		st := e.s.st
		now := time.Now()
		st.PatchSession("s1", store.SessionPatch{Machine: store.Str("box"), Cwd: store.Str("/w/site"), State: store.Str("busy"), HasPlugin: store.Bool(true),
			LimitNudges: store.Int(3), LimitNudgedAt: store.Int(now.Add(-tc.ago).Unix())})
		e.send(t, record.Record{Event: "StopFailure", SessionID: "s1", Payload: json.RawMessage(`{"session_id":"s1","error":"rate_limit"}`)}, ingest.Options{})
		e.s.watchLimits(now.Add(61 * time.Minute))
		if got := len(limitDeliveries(t, st, "s1")) == 1; got != tc.nudge {
			t.Fatalf("stopped %v after the nudge: nudged %v", tc.ago, got)
		}
		if got := len(active(t, st)) == 1; got == tc.nudge {
			t.Fatalf("stopped %v after the nudge: item %v", tc.ago, got)
		}
	}
}

// A session that takes its third nudge and an hour later still hasn't
// started a turn isn't nudged a fourth time: the human hears.
func TestUsageLimitConfirmedAtTheMost(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	now := time.Now()
	st.PatchSession("s1", store.SessionPatch{Machine: store.Str("box"), Cwd: store.Str("/w/site"), State: store.Str("idle"), HasPlugin: store.Bool(true),
		LimitHitAt: store.Int(now.Add(-4 * time.Hour).Unix()), LimitResetsAt: store.Int(now.Add(-3 * time.Hour).Unix()), LimitKind: store.Str("five_hour"), LimitNudges: store.Int(2)})
	e.s.watchLimits(now.Add(-2 * time.Hour))
	st.DB.Exec(`UPDATE deliveries SET status='confirmed', confirmed_at=? WHERE session_id='s1'`, now.Add(-2*time.Hour).Unix())
	e.s.watchLimits(now)
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 1 {
		t.Fatalf("%d nudges", len(ds))
	}
	a := active(t, st)
	if len(a) != 1 || !strings.Contains(a[0].Body, " and reset ") || strings.Contains(a[0].Body, "it resets") {
		t.Fatalf("items = %+v", a)
	}
}

// A nudge made before the session was resumed doesn't go out after it:
// whoever resumed it gets their time first. Until the records saying so are
// in, docket makes none.
func TestUsageLimitNudgeBeforeAResume(t *testing.T) {
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "laptop"
mode = "push"
`)
	st := e.s.st
	now := time.Now()
	st.PatchSession("s1", store.SessionPatch{Machine: store.Str("laptop"), Cwd: store.Str("/w/site"), HasPlugin: store.Bool(true), State: store.Str("waiting"),
		LimitHitAt: store.Int(now.Add(-3 * time.Hour).Unix()), LimitResetsAt: store.Int(now.Add(-2 * time.Hour).Unix()), LimitKind: store.Str("five_hour")})
	e.s.watchLimits(now.Add(-10 * time.Minute)) // made while the lid was shut
	st.DB.Exec(`UPDATE deliveries SET created_at=? WHERE session_id='s1'`, now.Add(-10*time.Minute).Unix())
	b, _ := json.Marshal(map[string]any{"v": 1, "id": "01M0000000000000000000000A", "ts": now.UTC().Format(time.RFC3339Nano), "machine": "laptop", "event": "SessionStart", "session_id": "s1",
		"payload": map[string]any{"session_id": "s1", "cwd": "/w/site", "source": "resume"}})
	sync := func(body string) int {
		t.Helper()
		reply, err := e.s.Receive("laptop", strings.NewReader(body+`{"_cursor":"seg-1.jsonl:1","_more":false}`+"\n"), nil, Hashes{Rules: "-", Context: "-"})
		if err != nil {
			t.Fatal(err)
		}
		return len(reply.Deliveries)
	}
	if n := sync(string(b) + "\n"); n != 0 {
		t.Fatal("handed out a nudge with the session's records still to ingest")
	}
	e.s.watchLimits(now.Add(time.Minute))
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 1 {
		t.Fatalf("nudged with the session's records still to ingest: %+v", ds)
	}
	if _, err := ingest.Process(st, 100); err != nil {
		t.Fatal(err)
	}
	if n := sync(""); n != 0 {
		t.Fatal("handed out a nudge made before the resume")
	}
	if ds := limitDeliveries(t, st, "s1"); ds[0].Status != "dropped" || !strings.Contains(ds[0].Error, "resumed") {
		t.Fatalf("deliveries = %+v", ds)
	}
	e.s.watchLimits(now.Add(5 * time.Minute))
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 1 {
		t.Fatal("nudged again just after the resume")
	}
	e.s.watchLimits(now.Add(61 * time.Minute))
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 2 {
		t.Fatal("not nudged an hour after the resume")
	}
}

// A laptop's sync drops a nudge for an earlier stop as the deliverer does.
func TestUsageLimitEarlierStopOnALaptop(t *testing.T) {
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "laptop"
mode = "push"
`)
	st := e.s.st
	now := time.Now()
	st.PatchSession("s1", store.SessionPatch{Machine: store.Str("laptop"), Cwd: store.Str("/w/site"), HasPlugin: store.Bool(true), State: store.Str("waiting"),
		LimitHitAt: store.Int(now.Add(-3 * time.Hour).Unix()), LimitResetsAt: store.Int(now.Add(-2 * time.Hour).Unix()), LimitKind: store.Str("five_hour")})
	e.s.watchLimits(now)
	st.PatchSession("s1", store.SessionPatch{LimitHitAt: store.Int(now.Unix()), LimitResetsAt: store.Int(now.Add(3 * time.Hour).Unix())})
	reply, err := e.s.Receive("laptop", strings.NewReader(`{"_cursor":"seg-1.jsonl:1","_more":false}`+"\n"), nil, Hashes{Rules: "-", Context: "-"})
	if err != nil || len(reply.Deliveries) != 0 {
		t.Fatalf("handed out %+v (%v)", reply.Deliveries, err)
	}
	if ds := limitDeliveries(t, st, "s1"); ds[0].Status != "dropped" || !strings.Contains(ds[0].Error, "earlier stop") {
		t.Fatalf("deliveries = %+v", ds)
	}
}

// A resume whose record comes late (dated before docket's last nudge)
// doesn't move that nudge back: a fruitless nudge right before the next
// stop still counts.
func TestUsageLimitLateResumeKeepsTheCount(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	now := time.Now()
	st.PatchSession("s1", store.SessionPatch{Machine: store.Str("box"), Cwd: store.Str("/w/site"), State: store.Str("waiting"), HasPlugin: store.Bool(true),
		LimitHitAt: store.Int(now.Add(-3 * time.Hour).Unix()), LimitNudges: store.Int(3), LimitNudgedAt: store.Int(now.Add(-20 * time.Minute).Unix())})
	ts := now.Add(-90 * time.Minute).UTC().Format(time.RFC3339Nano)
	b, _ := json.Marshal(map[string]any{"v": 1, "id": "01M0000000000000000000000A", "ts": ts, "machine": "box", "event": "SessionStart", "session_id": "s1",
		"payload": map[string]any{"session_id": "s1", "cwd": "/w/site", "source": "resume"}})
	st.IngestBatch("box", []store.RawEvent{{ID: "01M0000000000000000000000A", TS: ts, Event: "SessionStart", SessionID: "s1", Body: b}}, "")
	if _, err := ingest.Process(st, 100); err != nil {
		t.Fatal(err)
	}
	if x := sessionNow(t, st, "s1"); x.LimitNudgedAt != now.Add(-20*time.Minute).Unix() {
		t.Fatalf("nudged_at moved to %d", x.LimitNudgedAt)
	}
	e.send(t, record.Record{Event: "StopFailure", SessionID: "s1", Payload: json.RawMessage(`{"session_id":"s1","error":"rate_limit"}`)}, ingest.Options{})
	if x := sessionNow(t, st, "s1"); x.LimitNudges != 3 {
		t.Fatalf("count = %d", x.LimitNudges)
	}
}

// docket makes no nudge while records of the session are in but not yet
// ingested: they may say it carried on, or was resumed.
func TestUsageLimitWaitsForTheRecords(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	now := time.Now()
	st.PatchSession("s1", store.SessionPatch{Machine: store.Str("box"), Cwd: store.Str("/w/site"), State: store.Str("waiting"), HasPlugin: store.Bool(true),
		LimitHitAt: store.Int(now.Add(-3 * time.Hour).Unix()), LimitResetsAt: store.Int(now.Add(-2 * time.Hour).Unix()), LimitKind: store.Str("five_hour")})
	ts := now.UTC().Format(time.RFC3339Nano)
	b, _ := json.Marshal(map[string]any{"v": 1, "id": "01M0000000000000000000000A", "ts": ts, "machine": "box", "event": "Notification", "session_id": "s1",
		"payload": map[string]any{"session_id": "s1", "message": "Claude is waiting for your input"}})
	st.IngestBatch("box", []store.RawEvent{{ID: "01M0000000000000000000000A", TS: ts, Event: "Notification", SessionID: "s1", Body: b}}, "")
	e.s.watchLimits(now)
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 0 {
		t.Fatal("nudged with the session's records still to ingest")
	}
	if _, err := ingest.Process(st, 100); err != nil {
		t.Fatal(err)
	}
	e.s.watchLimits(now)
	if ds := limitDeliveries(t, st, "s1"); len(ds) != 1 {
		t.Fatal("not nudged once they were in")
	}
}

package server

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/store"
)

// A start that waits on Claude's "trust this folder?" question is shown as
// such within a minute, and Trust the folder answers it and lets it go on;
// Try again alone would only start another session that asks the same thing.
func TestStartWaitingOnFolderTrust(t *testing.T) {
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "box"
mode = "local"
[[lead]]
name = "docket"
machine = "box"
dir = "/srv/docket"
`)
	st := e.s.st
	e.captureStarts()
	screen := map[string]sessions.Peek{}
	var peeks int
	e.s.peekFn = func(ctx context.Context, m Machine, name string) (sessions.Peek, error) {
		peeks++
		return screen[name], nil
	}
	var trusted []string
	e.s.trustFn = func(ctx context.Context, m Machine, name, dir string) error {
		trusted = append(trusted, m.Name+" "+name+" "+dir)
		screen[name] = sessions.Peek{State: "running"}
		return nil
	}
	st.EnsureProject("docket", "")
	addIdea(t, e, "idea-trust001", "docket", "research")
	e.s.placeIdeas(e.ctx)
	i, _, _ := st.GetIdea("idea-trust001")
	if i.Status != store.IdeaStarting || i.SessionName != "idea-trust001-1" {
		t.Fatalf("idea = %+v", i)
	}
	run := i.SessionName

	// Too soon to look: Claude is still starting.
	screen[run] = sessions.Peek{State: "trust", Dir: "/srv/docket"}
	e.s.watchIdeas(e.ctx)
	if peeks != 0 {
		t.Fatalf("looked at a start %d time(s) before %s", peeks, trustCheckAfter)
	}

	// A minute in, the screen shows the question: the idea says so at once,
	// rather than failing after ten minutes with a generic error.
	st.EditIdea(i.ID, func(x *store.Idea) error { x.StartedAt = time.Now().Add(-time.Minute).Unix(); return nil })
	e.s.watchIdeas(e.ctx)
	i, _, _ = st.GetIdea("idea-trust001")
	if i.Status != store.IdeaFailed || i.Blocked != blockedTrust || !strings.Contains(i.Error, "/srv/docket") || !strings.Contains(i.Error, "box") {
		t.Fatalf("after the trust screen: %+v", i)
	}
	if body := get(e, "/ideas"); !strings.Contains(body, "/idea/idea-trust001/trust") || !strings.Contains(body, "Trust the folder") {
		t.Fatal("the Ideas page should offer Trust the folder")
	}

	// Trust the folder: docket answers that session's question, in its
	// folder, and the start goes on (the same session, not a new one).
	if r := form(e, "/idea/idea-trust001/trust"); r.Code != 200 {
		t.Fatal(r.Body)
	}
	if len(trusted) != 1 || trusted[0] != "box idea-trust001-1 /srv/docket" {
		t.Fatalf("trusted = %v", trusted)
	}
	i, _, _ = st.GetIdea("idea-trust001")
	if i.Status != store.IdeaStarting || i.Blocked != "" || i.Error != "" || i.SessionName != run || time.Since(time.Unix(i.StartedAt, 0)) > time.Minute {
		t.Fatalf("after Trust the folder: %+v", i)
	}
	if r := form(e, "/idea/idea-trust001/trust"); r.Code == 200 {
		t.Fatal("Trust the folder only works on an idea waiting for it")
	}

	// The session reports in: researching.
	e.send(t, record.Record{Event: "SessionStart", SessionID: "trusted-sess", Cwd: "/srv/docket", Env: map[string]string{"DOCKET_IDEA": "idea-trust001", "DOCKET_RUN": run}}, ingest.Options{})
	if i, _, _ = st.GetIdea("idea-trust001"); i.Status != store.IdeaResearching || i.SessionID != "trusted-sess" {
		t.Fatalf("after report-in: %+v", i)
	}
}

// Someone answered the question in the terminal instead: the idea's own run
// reporting in revives it.
func TestTrustAnsweredInTheTerminalRevivesTheIdea(t *testing.T) {
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "box"
mode = "local"
[[lead]]
name = "docket"
machine = "box"
dir = "/srv/docket"
`)
	st := e.s.st
	e.captureStarts()
	e.s.peekFn = func(ctx context.Context, m Machine, name string) (sessions.Peek, error) {
		return sessions.Peek{State: "trust", Dir: "/srv/docket"}, nil
	}
	st.EnsureProject("docket", "")
	addIdea(t, e, "idea-trust002", "docket", "build")
	e.s.placeIdeas(e.ctx)
	st.EditIdea("idea-trust002", func(x *store.Idea) error { x.StartedAt = time.Now().Add(-time.Minute).Unix(); return nil })
	e.s.watchIdeas(e.ctx)
	i, _, _ := st.GetIdea("idea-trust002")
	if i.Blocked != blockedTrust {
		t.Fatalf("idea = %+v", i)
	}
	// An earlier run of the idea reporting in doesn't count.
	e.send(t, record.Record{Event: "SessionStart", SessionID: "old-run", Cwd: "/srv/docket", Env: map[string]string{"DOCKET_IDEA": "idea-trust002", "DOCKET_RUN": "idea-trust002-0"}}, ingest.Options{})
	if i, _, _ = st.GetIdea("idea-trust002"); i.Status != store.IdeaFailed || i.SessionID != "" {
		t.Fatalf("an earlier run revived it: %+v", i)
	}
	e.send(t, record.Record{Event: "SessionStart", SessionID: "answered", Cwd: "/srv/docket", Env: map[string]string{"DOCKET_IDEA": "idea-trust002", "DOCKET_RUN": i.SessionName}}, ingest.Options{})
	if i, _, _ = st.GetIdea("idea-trust002"); i.Status != store.IdeaBuilding || i.SessionID != "answered" || i.Blocked != "" || i.Error != "" {
		t.Fatalf("after report-in: %+v", i)
	}
}

// A start that failed before docket looked for the question (it timed out
// after ten minutes) is looked at once, and gets the button too.
func TestFailedStartIsCheckedOnceForTheTrustQuestion(t *testing.T) {
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "box"
mode = "local"
`)
	st := e.s.st
	var peeks int
	e.s.peekFn = func(ctx context.Context, m Machine, name string) (sessions.Peek, error) {
		peeks++
		return sessions.Peek{State: "trust", Dir: "/srv/x"}, nil
	}
	st.AddIdea(store.Idea{ID: "idea-trust003", Project: "x", Title: "Old", Status: store.IdeaFailed, Machine: "box", Dir: "/srv/x", SessionName: "idea-trust003-2",
		Error: "the session on box didn't report in within 10 minutes"})
	e.s.watchIdeas(e.ctx)
	e.s.watchIdeas(e.ctx)
	i, _, _ := st.GetIdea("idea-trust003")
	if peeks != 1 || i.Blocked != blockedTrust || i.Status != store.IdeaFailed || !strings.Contains(i.Error, "/srv/x") {
		t.Fatalf("peeks %d, idea %+v", peeks, i)
	}
	// Try again starts afresh: the new run isn't marked until it asks too.
	if r := form(e, "/idea/idea-trust003/retry"); r.Code != 200 {
		t.Fatal(r.Body)
	}
	if i, _, _ = st.GetIdea("idea-trust003"); i.Status != store.IdeaQueued || i.Blocked != "" {
		t.Fatalf("after Try again: %+v", i)
	}
}

// On a laptop, the sync reports idea sessions waiting on the question, and
// Trust the folder goes back with the next sync.
func TestLaptopStartWaitingOnFolderTrust(t *testing.T) {
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "mac"
mode = "push"
`)
	st := e.s.st
	e.captureStarts()
	st.EnsureProject("docket", "")
	st.LearnDir("mac", "/Users/c/code/docket", "docket", true)
	st.MachineSeen("mac")
	addIdea(t, e, "idea-trust004", "docket", "research")
	e.s.placeIdeas(e.ctx)
	reply, err := e.s.Receive("mac", strings.NewReader(`{"_cursor":"","_more":false}`+"\n"), nil, Hashes{Rules: "-", Context: "-"})
	if err != nil || len(reply.Starts) != 1 {
		t.Fatalf("starts = %+v, %v", reply.Starts, err)
	}
	run := reply.Starts[0].Name

	// Another machine's session of the same name, and a name no idea has, change nothing.
	e.s.ApplyTrustBlocked("box", map[string]string{run: "/Users/c/code/docket"})
	e.s.ApplyTrustBlocked("mac", map[string]string{"idea-zzzzzzzz-1": "/x"})
	if i, _, _ := st.GetIdea("idea-trust004"); i.Status != store.IdeaStarting {
		t.Fatalf("idea = %+v", i)
	}
	e.s.ApplyTrustBlocked("mac", map[string]string{run: "/Users/c/code/docket"})
	i, _, _ := st.GetIdea("idea-trust004")
	if i.Status != store.IdeaFailed || i.Blocked != blockedTrust || !strings.Contains(i.Error, "/Users/c/code/docket") {
		t.Fatalf("after the report: %+v", i)
	}
	if r := form(e, "/idea/idea-trust004/trust"); r.Code != 200 {
		t.Fatal(r.Body)
	}
	if i, _, _ = st.GetIdea("idea-trust004"); i.Status != store.IdeaStarting {
		t.Fatalf("after Trust the folder: %+v", i)
	}
	// The sync that hands it out still reports the question it saw before
	// answering: that mustn't undo the tap.
	e.s.ApplyTrustBlocked("mac", map[string]string{run: "/Users/c/code/docket"})
	reply, _ = e.s.Receive("mac", strings.NewReader(`{"_cursor":"","_more":false}`+"\n"), nil, Hashes{Rules: "-", Context: "-"})
	if len(reply.Starts) != 1 || reply.Starts[0].Op != "trust" || reply.Starts[0].Name != run || reply.Starts[0].Cwd != "/Users/c/code/docket" {
		t.Fatalf("handed out = %+v", reply.Starts)
	}
	e.s.ApplyTrustBlocked("mac", map[string]string{run: "/Users/c/code/docket"})
	if i, _, _ = st.GetIdea("idea-trust004"); i.Status != store.IdeaStarting {
		t.Fatalf("a report from before the answer undid it: %+v", i)
	}
	// Long after, the question is still there (the answer didn't take): the
	// button comes back.
	st.DB.Exec(`UPDATE starts SET sent_at=? WHERE op='trust'`, time.Now().Add(-5*time.Minute).Unix())
	e.s.ApplyTrustBlocked("mac", map[string]string{run: "/Users/c/code/docket"})
	if i, _, _ = st.GetIdea("idea-trust004"); i.Blocked != blockedTrust {
		t.Fatalf("idea = %+v", i)
	}
}

// Review fixes: a failed answer says why; a tap made while the laptop sleeps
// waits for it; a second tap is refused; old failures of other kinds keep
// their reason; only an idea that waited on the human revives.
func TestTrustAnswersThatGoWrong(t *testing.T) {
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "mac"
mode = "push"
[[lead]]
name = "site"
machine = "box"
dir = "/srv/site"
`)
	st := e.s.st
	e.captureStarts()

	// Local: the answer fails, so the idea is waiting again and says why.
	e.s.peekFn = func(ctx context.Context, m Machine, name string) (sessions.Peek, error) {
		return sessions.Peek{State: "trust", Dir: "/srv/site"}, nil
	}
	e.s.trustFn = func(ctx context.Context, m Machine, name, dir string) error {
		return errors.New("the selection moved")
	}
	st.EnsureProject("site", "")
	addIdea(t, e, "idea-trust005", "site", "research")
	e.s.placeIdeas(e.ctx)
	st.EditIdea("idea-trust005", func(x *store.Idea) error { x.StartedAt = time.Now().Add(-time.Minute).Unix(); return nil })
	e.s.watchIdeas(e.ctx)
	if r := form(e, "/idea/idea-trust005/trust"); r.Code == 200 || !strings.Contains(r.Body.String(), "the selection moved") {
		t.Fatalf("a failed answer should say so: %d %s", r.Code, r.Body)
	}
	i, _, _ := st.GetIdea("idea-trust005")
	if i.Status != store.IdeaFailed || i.Blocked != blockedTrust || !strings.Contains(i.Error, "the selection moved") {
		t.Fatalf("after a failed answer: %+v", i)
	}

	// A laptop: its answer fails there, and the idea says why.
	st.EnsureProject("docket", "")
	st.LearnDir("mac", "/Users/c/code/docket", "docket", true)
	st.MachineSeen("mac")
	addIdea(t, e, "idea-trust006", "docket", "research")
	e.s.placeIdeas(e.ctx)
	reply, _ := e.s.Receive("mac", strings.NewReader(`{"_cursor":"","_more":false}`+"\n"), nil, Hashes{Rules: "-", Context: "-"})
	if len(reply.Starts) != 1 {
		t.Fatalf("starts = %+v", reply.Starts)
	}
	run := reply.Starts[0].Name
	e.s.ApplyTrustBlocked("mac", map[string]string{run: "/Users/c/code/docket"})
	if r := form(e, "/idea/idea-trust006/trust"); r.Code != 200 {
		t.Fatal(r.Body)
	}
	if r := form(e, "/idea/idea-trust006/trust"); r.Code == 200 {
		t.Fatal("a second tap went through")
	}
	// The laptop sleeps for an hour: the tap waits for it, rather than the
	// idea failing as if Claude hadn't launched.
	st.EditIdea("idea-trust006", func(x *store.Idea) error { x.StartedAt = time.Now().Add(-time.Hour).Unix(); return nil })
	e.s.watchIdeas(e.ctx)
	if i, _, _ = st.GetIdea("idea-trust006"); i.Status != store.IdeaStarting {
		t.Fatalf("a pending answer should hold the idea: %+v", i)
	}
	// But not forever: after a long sleep it says so, and can be dismissed;
	// the button stays, and the late answer still goes out.
	st.EditIdea("idea-trust006", func(x *store.Idea) error {
		x.StartedAt = time.Now().Add(-laptopSilence - time.Minute).Unix()
		return nil
	})
	e.s.watchIdeas(e.ctx)
	if i, _, _ = st.GetIdea("idea-trust006"); i.Status != store.IdeaFailed || i.Blocked != blockedTrust || !strings.Contains(i.Error, "hasn't synced") {
		t.Fatalf("after a long sleep: %+v", i)
	}
	reply, _ = e.s.Receive("mac", strings.NewReader(`{"_cursor":"","_more":false}`+"\n"), nil, Hashes{Rules: "-", Context: "-"})
	if len(reply.Starts) != 1 || reply.Starts[0].Op != "trust" {
		t.Fatalf("handed out = %+v", reply.Starts)
	}
	e.sendFrom(t, "mac", record.Record{Event: "session.trusted", Payload: json.RawMessage(`{"start_id":"` + reply.Starts[0].ID + `","ok":false,"error":"Claude is asking about /elsewhere"}`)})
	if i, _, _ = st.GetIdea("idea-trust006"); i.Status != store.IdeaFailed || i.Blocked != blockedTrust || !strings.Contains(i.Error, "/elsewhere") {
		t.Fatalf("after the laptop's failed answer: %+v", i)
	}
	// The next sync's report keeps the reason.
	e.s.ApplyTrustBlocked("mac", map[string]string{run: "/Users/c/code/docket"})
	if i, _, _ = st.GetIdea("idea-trust006"); !strings.Contains(i.Error, "/elsewhere") {
		t.Fatalf("the reason was lost: %+v", i)
	}
}

func TestOnlyAStartThatNeverReportedInIsRechecked(t *testing.T) {
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "box"
mode = "local"
`)
	st := e.s.st
	var peeks int
	fail := true
	e.s.peekFn = func(ctx context.Context, m Machine, name string) (sessions.Peek, error) {
		peeks++
		if fail {
			return sessions.Peek{}, errors.New("ssh: connect timed out")
		}
		return sessions.Peek{State: "trust", Dir: "/srv/x"}, nil
	}
	// A placement failure keeps its own reason, even though an older run's
	// session still waits on the question.
	st.AddIdea(store.Idea{ID: "idea-trust007", Project: "x", Title: "Clone", Status: store.IdeaFailed, Machine: "box", Dir: "/srv/x", SessionName: "idea-trust007-1",
		Error: "cloning failed: no such repository"})
	// A timed-out start whose machine is briefly unreachable is looked at again.
	st.AddIdea(store.Idea{ID: "idea-trust008", Project: "x", Title: "Old", Status: store.IdeaFailed, Machine: "box", Dir: "/srv/x", SessionName: "idea-trust008-1",
		Error: "the session on box didn't report in within 10 minutes"})
	e.s.watchIdeas(e.ctx)
	fail = false
	e.s.watchIdeas(e.ctx)
	e.s.watchIdeas(e.ctx)
	if i, _, _ := st.GetIdea("idea-trust007"); i.Blocked != "" || !strings.Contains(i.Error, "cloning failed") {
		t.Fatalf("a placement failure was relabelled: %+v", i)
	}
	if i, _, _ := st.GetIdea("idea-trust008"); i.Blocked != blockedTrust || peeks != 2 {
		t.Fatalf("peeks %d, idea %+v", peeks, i)
	}

	// A failed idea that didn't wait on the human isn't revived by an
	// event from its run (Research it, then placement failed).
	st.AddIdea(store.Idea{ID: "idea-trust009", Project: "x", Title: "R", Route: "research", Status: store.IdeaFailed, Machine: "box", Dir: "/srv/x", SessionName: "idea-trust009-1",
		Error: "cloning failed"})
	e.send(t, record.Record{Event: "SessionStart", SessionID: "stale-run", Cwd: "/srv/x", Env: map[string]string{"DOCKET_IDEA": "idea-trust009", "DOCKET_RUN": "idea-trust009-1"}}, ingest.Options{})
	if i, _, _ := st.GetIdea("idea-trust009"); i.Status != store.IdeaFailed {
		t.Fatalf("revived: %+v", i)
	}
}

// The session itself is gone: no Trust the folder button that can't work.
func TestTrustAnswerForAGoneSessionOffersTryAgain(t *testing.T) {
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "box"
mode = "local"
[[lead]]
name = "site"
machine = "box"
dir = "/srv/site"
`)
	st := e.s.st
	e.captureStarts()
	e.s.peekFn = func(ctx context.Context, m Machine, name string) (sessions.Peek, error) {
		return sessions.Peek{State: "trust", Dir: "/srv/site"}, nil
	}
	e.s.trustFn = func(ctx context.Context, m Machine, name, dir string) error {
		return errors.New(sessions.GoneMsg + "; Try again starts a new one")
	}
	st.EnsureProject("site", "")
	addIdea(t, e, "idea-trust010", "site", "research")
	e.s.placeIdeas(e.ctx)
	st.EditIdea("idea-trust010", func(x *store.Idea) error { x.StartedAt = time.Now().Add(-time.Minute).Unix(); return nil })
	e.s.watchIdeas(e.ctx)
	form(e, "/idea/idea-trust010/trust")
	i, _, _ := st.GetIdea("idea-trust010")
	if i.Status != store.IdeaFailed || i.Blocked != "" || !strings.Contains(i.Error, "Try again") {
		t.Fatalf("idea = %+v", i)
	}
	if body := get(e, "/ideas"); strings.Contains(body, "/idea/idea-trust010/trust") {
		t.Fatal("a dead Trust the folder button")
	}
}

// Dismissed while its tap waited for the laptop: the answer is withdrawn, so
// the dismissed idea's session never starts.
func TestDismissWithdrawsAWaitingTrustAnswer(t *testing.T) {
	e := newEnv(t, `person = "Cole"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "mac"
mode = "push"
`)
	st := e.s.st
	e.captureStarts()
	st.EnsureProject("docket", "")
	st.LearnDir("mac", "/Users/c/code/docket", "docket", true)
	st.MachineSeen("mac")
	addIdea(t, e, "idea-trust011", "docket", "research")
	e.s.placeIdeas(e.ctx)
	reply, _ := e.s.Receive("mac", strings.NewReader(`{"_cursor":"","_more":false}`+"\n"), nil, Hashes{Rules: "-", Context: "-"})
	run := reply.Starts[0].Name
	e.s.ApplyTrustBlocked("mac", map[string]string{run: "/Users/c/code/docket"})
	if r := form(e, "/idea/idea-trust011/trust"); r.Code != 200 {
		t.Fatal(r.Body)
	}
	st.EditIdea("idea-trust011", func(x *store.Idea) error {
		x.StartedAt = time.Now().Add(-laptopSilence - time.Minute).Unix()
		return nil
	})
	e.s.watchIdeas(e.ctx)
	if r := form(e, "/idea/idea-trust011/dismiss"); r.Code != 200 {
		t.Fatal(r.Body)
	}
	reply, _ = e.s.Receive("mac", strings.NewReader(`{"_cursor":"","_more":false}`+"\n"), nil, Hashes{Rules: "-", Context: "-"})
	for _, s := range reply.Starts {
		if s.Op == "trust" {
			t.Fatalf("a dismissed idea's answer went out: %+v", reply.Starts)
		}
	}
}

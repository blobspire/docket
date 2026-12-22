// Package ingest turns raw spool records into sessions and queue items.
//
// Agents decide what reaches the human: nothing here guesses from chat text.
// Rules are deterministic and no model reads anything.
//   - cli.file / cli.add / cli.done: items an agent filed, added to or resolved
//   - StopFailure / auth notifications: Claude login or billing failures, which
//     an agent can't file itself because it can't run (one item per machine)
//   - Notification / Stop / UserPromptSubmit / SessionEnd: session state (the
//     server raises a lead stuck on a dialog; see the server's health checks)
//   - docket.receipt: an answer reached its session
package ingest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/blobspire/docket/internal/plain"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
	"github.com/blobspire/docket/internal/ulid"
	"github.com/blobspire/docket/internal/usage"
)

// Sources an item can come from. Notification-based items close on their own
// when the session continues; filed items stay until someone resolves them.
const (
	SrcCLI          = "cli"
	SrcNotification = "notification"
	SrcFailure      = "stop_failure"
	SrcWatchdog     = "watchdog"
	SrcEmail        = "email" // docket wrote it from an email
)

// maxLimitAhead is the furthest ahead a usage limit's reset is believed
// (seconds): the weekly limit's window, and a day to spare.
const maxLimitAhead = 8 * 24 * 3600

// limitWorked is how long after docket's nudge a session stopped by a usage
// limit again must have run for the nudge to count as having worked
// (seconds): a limit that hadn't reset stops it at once.
const limitWorked = 3600

// Critical health errors: the session can't continue until the human acts.
var criticalErrors = map[string]bool{
	"authentication_failed": true, "oauth_org_not_allowed": true, "account_on_hold": true,
	"billing_error": true, "cloud_credential_error": true,
}

// correctionRe spots prompts where the human corrects or redirects an agent:
// raw material for the preference rules the brain proposes.
var correctionRe = regexp.MustCompile(`(?i)^\s*(no[,.! ]|nope|don'?t|do not|stop|actually|instead|wrong|that'?s not|not what i|why did you|why are you|please don'?t|never |always |i said|i told you|we (already|don'?t)|you should(n'?t)?|remember (to|that))`)

var nonceRe = regexp.MustCompile(`\[docket (dk-[0-9a-z]{8} )?#([0-9a-z]{6,16})\]`)

// Options carry what ingest needs to know from the server's config.
type Options struct {
	// LeadProject maps a lead name to its project ("" if unknown).
	LeadProject func(lead string) string
	// SystemProject is where docket's own health items go (logins, machines).
	SystemProject string
	// HelperClosed hears that an agent docket started to answer a question
	// closed an item (the agent that filed it doesn't know).
	HelperClosed func(it store.Item, note string)
	// Message routes an agent's docket send (nil: dropped).
	Message func(r record.Record) error
	// Machine is what the server's config says of a machine: known (still
	// configured) and shared (other people use it). Nil: every machine is
	// trusted alike, and no session moves between machines.
	Machine func(name string) (known, shared bool)
	// LeadMachine is the machine a configured lead runs on ("" for none):
	// only that machine's records speak for the lead.
	LeadMachine func(lead string) string
	// MayWork reports whether a machine may work on a project: any of them
	// on your own machines; on a shared one, only those its config gives it.
	// Nil: any.
	MayWork func(machine, project string) bool
	// Your own machines, and the shared ones: ingest takes the first's
	// records before the second's (nil: all in one queue).
	Own, Shared []string
}

// mayWork is MayWork, or yes without one.
func (o Options) mayWork(machine, project string) bool {
	return o.MayWork == nil || o.MayWork(machine, project)
}

// A shared machine's evidence: at most this many files an item, each at
// most this big.
const (
	maxSharedEvidence = 10
	maxSharedBlob     = 8 << 20
)

// sharedEvidence is what docket takes of the files a shared machine attaches
// to an item: docket fetches every file filed, so they're bounded, in
// number for the item and in size each.
func sharedEvidence(s *store.Store, itemID string, evs []record.Evidence) []record.Evidence {
	have, _ := s.Evidence(itemID)
	var out []record.Evidence
	for _, ev := range evs {
		if len(have)+len(out) >= maxSharedEvidence {
			break
		}
		if ev.Size > 0 && ev.Size <= maxSharedBlob {
			out = append(out, ev)
		}
	}
	return out
}

// MaxSharedSessions bounds the running sessions a shared machine can have
// docket track: more than anyone runs, so the rest is noise. (A variable
// only so tests can make the floods that reach it smaller.)
var MaxSharedSessions = 300

// shared reports a machine other people use: its records are trusted only
// with what is its own.
func (o Options) shared(machine string) bool {
	if o.Machine == nil {
		return false
	}
	_, sh := o.Machine(machine)
	return sh
}

// mayMove reports whether a record from machine to may speak for a session
// docket knows on machine owner: a session can move between your own
// machines, or off one no longer configured, but never to or from a shared
// one (whose records could name any id).
func (o Options) mayMove(owner, to string) bool {
	if o.Machine == nil {
		return false
	}
	known, sh := o.Machine(owner)
	if !known {
		return !o.shared(to)
	}
	return !sh && !o.shared(to)
}

// agentKey is an agent's --key as docket stores it. A shared machine's keys
// are its own: they can't merge into, rewrite or close another machine's
// item.
func (o Options) agentKey(key, machine string) string {
	k := keyNorm(key)
	if o.shared(machine) {
		k = "@" + machine + ":" + k
	}
	return k
}

func (o Options) system() string {
	if o.SystemProject != "" {
		return o.SystemProject
	}
	return "system"
}

// Process applies every unprocessed event, oldest first. It returns how many
// events it handled.
func Process(s *store.Store, batch int) (int, error) { return ProcessWith(s, batch, Options{}) }

// ProcessWith is Process with server configuration.
func ProcessWith(s *store.Store, batch int, o Options) (int, error) {
	total := 0
	for {
		evs, err := s.Unprocessed(batch, o.Own, o.Shared)
		if err != nil {
			return total, err
		}
		if len(evs) == 0 {
			return total, nil
		}
		for _, e := range evs {
			if err := apply(s, e, o); err != nil {
				return total, fmt.Errorf("ingest %s: %w", e.ID, err)
			}
			if err := s.MarkProcessed(e.ID); err != nil {
				return total, err
			}
			total++
		}
		s.Bump()
	}
}

// legacy is a v0 record written by the plugin shim when the binary was missing.
type legacy struct {
	V     int             `json:"v"`
	TS    string          `json:"ts"`
	Event string          `json:"event"`
	Raw   json.RawMessage `json:"raw"`
}

type payload struct {
	SessionID        string          `json:"session_id"`
	Cwd              string          `json:"cwd"`
	TranscriptPath   string          `json:"transcript_path"`
	Source           string          `json:"source"`
	Reason           string          `json:"reason"`
	Prompt           string          `json:"prompt"`
	NotificationType string          `json:"notification_type"`
	Message          string          `json:"message"`
	Title            string          `json:"title"`
	ToolName         string          `json:"tool_name"`
	ToolInput        json.RawMessage `json:"tool_input"`
	Error            string          `json:"error"`
	ErrorDetails     string          `json:"error_details"`
	LastMessage      string          `json:"last_assistant_message"`
	StopHookActive   bool            `json:"stop_hook_active"`
	AgentID          string          `json:"agent_id"`
	// Added by docket's hook to a usage limit's StopFailure: when the limit
	// resets (unix seconds) and which limit it is.
	ResetsAt int64  `json:"docket_resets_at"`
	Limit    string `json:"docket_limit"`
}

func apply(s *store.Store, e store.RawEvent, o Options) error {
	var r record.Record
	if err := json.Unmarshal(e.Body, &r); err != nil {
		return nil // unreadable record: keep it in events, skip it here
	}
	if r.V == 0 {
		var l legacy
		if json.Unmarshal(e.Body, &l) == nil && len(l.Raw) > 0 {
			r.Event, r.TS, r.Payload = l.Event, l.TS, l.Raw
			r.Machine = e.Machine
		}
	}
	// The machine is the one the server collected the record from (its name
	// in the server config), not whatever the record calls itself.
	if e.Machine != "" {
		r.Machine = e.Machine
	}
	var p payload
	if len(r.Payload) > 0 {
		_ = json.Unmarshal(r.Payload, &p)
	}
	sid := firstNonEmpty(r.SessionID, p.SessionID)
	cwd := firstNonEmpty(r.Cwd, p.Cwd)
	at := parseTS(r.TS)
	// A record can name any session id. A malformed one is dropped, and one
	// docket knows on another machine isn't this record's: it must not move
	// that session here, end it, or file and send in its name.
	if sid != "" && !store.SessionIDOK(sid) {
		sid = ""
	}
	if owner := s.SessionMachine(sid); sid != "" && owner != "" && owner != r.Machine && !o.mayMove(owner, r.Machine) {
		if !strings.HasPrefix(r.Event, "cli.") {
			return nil
		}
		sid = ""
	}
	r.SessionID = sid
	// Only a lead's own machine speaks for it (its jobs, items, sessions).
	if r.Lead != "" && o.LeadMachine != nil && o.LeadMachine(r.Lead) != r.Machine {
		r.Lead = ""
	}
	shared := o.shared(r.Machine)
	// A shared machine can't make docket track sessions without end: past
	// the cap, its least recently active session is taken for ended.
	if shared && sid != "" && !strings.HasPrefix(r.Event, "cli.") && s.SessionMachine(sid) == "" {
		s.MakeRoomForSession(r.Machine, MaxSharedSessions)
	}
	// Nor can it date itself in the future (the newest sessions come first).
	if now := time.Now().Unix(); at > now {
		at = now
	}

	// Every event refreshes what we know about its session.
	if sid != "" && !strings.HasPrefix(r.Event, "cli.") && !strings.HasPrefix(r.Event, "backfill.") {
		patch := store.SessionPatch{Machine: store.Str(r.Machine), LastEventAt: store.Int(at), HasPlugin: store.Bool(true)}
		if record.AgentOK(r.Agent) {
			patch.Agent = store.Str(r.Agent)
		}
		if cwd != "" {
			patch.Cwd = store.Str(cwd)
		}
		if r.Lead != "" {
			patch.Lead = store.Str(r.Lead)
		}
		if tp := firstNonEmpty(r.TranscriptPath, p.TranscriptPath); tp != "" {
			patch.TranscriptPath = store.Str(tp)
		}
		if pane := r.Env["TMUX_PANE"]; pane != "" && r.Env["TMUX"] != "" {
			patch.Tmux = store.Str(pane)
		}
		idea := r.Env["DOCKET_IDEA"]
		if idea != "" && shared && !ideaOn(s, idea, r.Machine) {
			idea = ""
		}
		help := r.Env["DOCKET_HELP"]
		if _, ok := ownRun(s, r); help != "" && shared && !ok {
			help = "" // a shared machine's session is a helper only by a run docket started there
		}
		if by := firstNonEmpty(idea, help); by != "" {
			patch.Idea = store.Str(by)
			if run := r.Env["DOCKET_RUN"]; run != "" {
				patch.Run = store.Str(run)
			}
		}
		if err := s.PatchSession(sid, patch); err != nil {
			return err
		}
		if idea != "" {
			if _, err := s.IdeaSessionSeen(idea, sid, r.Machine, r.Env["DOCKET_RUN"]); err != nil {
				return err
			}
		}
		if help != "" {
			if err := s.RunSeen(help, sid, r.Machine, r.Env["DOCKET_RUN"]); err != nil {
				return err
			}
		}
	}

	base := store.Item{Machine: r.Machine, SessionID: sid, Lead: r.Lead, Cwd: cwd, CreatedAt: at}

	switch r.Event {
	case "cli.file":
		return fileItem(s, r, base, o)

	case "cli.add":
		var a struct {
			ItemID   string            `json:"item_id"`
			Text     string            `json:"text"`
			Evidence []record.Evidence `json:"evidence"`
			Record   string            `json:"record"`
		}
		_ = json.Unmarshal(r.Payload, &a)
		it, ok, _ := s.ResolveItem(a.ItemID)
		// A shared machine adds only to its own items, apart from the
		// answers of the agent docket started there for an item.
		onlyAnswer := ok && shared && it.Machine != r.Machine
		if !ok || onlyAnswer && !helpsWith(s, r, it) {
			return nil
		}
		if onlyAnswer {
			a.Evidence = nil // it answers, and that's all
		} else if shared {
			a.Evidence = sharedEvidence(s, it.ID, a.Evidence)
		}
		// (An agent that's only answering questions leaves another's as it is.)
		if rec := recordLine(a.Record); rec != "" && (sid != "" && it.SessionID == sid || helperFrom(s, sid, r) == "") {
			if err := s.SetRecord(it.ID, rec); err != nil {
				return err
			}
		}
		for _, ev := range a.Evidence {
			s.AddEvidence(store.Evidence{SHA256: ev.SHA256, ItemID: it.ID, Name: ev.Name, Mime: ev.Mime, Size: ev.Size})
		}
		// Last: once the question is answered, an open page has all of it.
		if a.Text != "" {
			text := clip(a.Text, 20000)
			answered, _, err := answer(s, it, e.ID, sid, r, text)
			if err == nil && !answered { // (the agent docket started for it has always answered)
				err = s.AppendToItem(it.ID, text)
			}
			return err
		}
		return nil

	case "cli.done":
		d := r.Done
		if d == nil {
			return nil
		}
		var it store.Item
		var ok bool
		switch {
		case d.ItemID != "":
			it, ok, _ = s.ResolveItem(d.ItemID)
		case d.Key != "" && helperFrom(s, sid, r) != "":
			it, ok = s.CurrentByKey(helperKey(helperFrom(s, sid, r), sid, d.Key)) // only what it filed itself
		case d.Key != "":
			byKey := func(k string) (it store.Item, ok bool) {
				if p := store.Slug(d.Project); p != "" {
					it, ok = s.ActiveByKey("key:" + p + ":" + k)
				}
				if !ok {
					it, ok = s.MovedByKey(k, store.Slug(d.Project), sid, r.Machine)
				}
				// The project resolved now may differ from the one at filing time
				// (a folder default vs. an explicit --project then); only an
				// explicitly named project rules out looking elsewhere.
				pk := ""
				if p := store.Slug(d.Project); p != "" {
					pk = "key:" + p + ":" + k
				}
				// This session's own first (open, then an answer it has and
				// hasn't closed), then the machine's.
				if !ok && !d.Explicit {
					it, ok = s.ActiveByAgentKey(k, sid, "")
				}
				if !ok {
					it, ok = s.DeliveredBySession(pk, k, sid, !d.Explicit)
				}
				// The exact project-scoped key before a bare key in another
				// project, so a shared key (tests, ci, deploy) closes this
				// project's item first. (The machine-wide fallback below can
				// still reach another session's open item when nothing else
				// matches, as it always has.)
				if !ok {
					it, ok = s.DeliveredOnMachine(pk, r.Machine)
				}
				if !ok && !d.Explicit {
					it, ok = s.ActiveByAgentKey(k, "", r.Machine)
				}
				// No project at all (outside any repository): the one
				// delivered item with this key filed from this folder by a
				// session that's gone (this one, before a /clear or resume).
				if !ok && pk == "" {
					it, ok = s.DeliveredOnMachineByKey(k, r.Machine, cwd)
				}
				return it, ok
			}
			it, ok = byKey(o.agentKey(d.Key, r.Machine))
			if !ok && shared {
				// Filed before keys were scoped by machine: its own only.
				if old, found := byKey(keyNorm(d.Key)); found && old.Machine == r.Machine {
					it, ok = old, true
				}
			}
		}
		if shared && it.Machine != r.Machine {
			// A shared machine closes only its own items. The agent docket
			// started there for one can answer with the note, though.
			if ok && helpsWith(s, r, it) {
				_, _, err := answer(s, it, e.ID, sid, r, clip(d.Note, 20000))
				return err
			}
			return nil
		}
		// An agent may answer the human's question about an item with a
		// done and a note: the note is the answer.
		byHelper, answers := "", false
		if ok {
			var err error
			if answers, _, err = answer(s, it, e.ID, sid, r, clip(d.Note, 20000)); err != nil {
				return err
			}
			byHelper = helperFrom(s, sid, r)
		}
		// docket closes its own alerts, once what they're about is fixed, and
		// only the human decides on a rule or an email. A helper asked about
		// one (or any other item) can say it's done, but not close these.
		if byHelper != "" && !helperMayClose(it) {
			return nil
		}
		// Only an item that still needs someone (or one whose answer the
		// agent has, waiting for it to close the loop): an agent's "done"
		// must never overwrite the human's dismissal or "not worth my time".
		if !ok {
			return nil
		}
		// Closed now (in one transaction: an Undo of the human's close can't
		// come in between). One the human closed first (they did it
		// themselves, say) keeps the agent's close (and note) beside theirs,
		// which stands; an Undo of theirs leaves it closed by the agent. A
		// note that answers a question isn't a close of theirs, nor is a
		// close by an agent docket started to answer one about another's item
		// (a helper: Undo reopens it, as for any close of yours).
		by := byHelper
		if sid != "" && it.SessionID == sid {
			by = "" // its own
		}
		closed, err := s.AgentCloses(it.ID, d.Note, clip(strings.TrimSpace(d.Note), 2000), func(action, prev string) bool {
			return !answers && by == "" && humanClosed(action, prev)
		})
		if err != nil || !closed {
			return err // (it was closed already)
		}
		if by != "" || s.Get(store.ClosedBy+it.ID) != "" {
			s.Set(store.ClosedBy+it.ID, by)
		}
		if by != "" && o.HelperClosed != nil {
			o.HelperClosed(it, d.Note)
		}
		return nil

	case "SessionStart":
		patch := store.SessionPatch{State: store.Str("idle"), StartedAt: store.Int(at), EndedAt: store.Int(0)}
		// A session compacting mid-turn is the same run. /clear is someone
		// starting afresh: the stop is history. A resumed one (its process
		// may have gone without a SessionEnd) still has the stopped work,
		// but whoever resumed it may be about to type: docket gives them
		// the time it gives a nudge before nudging.
		switch p.Source {
		case "compact":
		case "clear":
			patch.LimitHitAt, patch.LimitNudges = store.Int(0), store.Int(0)
		default:
			if x, ok, _ := s.GetSession(sid); ok && x.LimitHitAt > 0 && at > x.LimitNudgedAt {
				patch.LimitNudgedAt = store.Int(at)
			}
		}
		return s.PatchSession(sid, patch)

	case "UserPromptSubmit":
		patch := store.SessionPatch{State: store.Str("busy"), WaitingFor: store.Str(""), WaitingSince: store.Int(0)}
		// A turn begun once the usage limit that stopped the session has
		// reset is the session carrying on (if the limit stops it again,
		// its StopFailure says so).
		if x, ok, _ := s.GetSession(sid); ok && x.LimitHitAt > 0 && x.LimitResetsAt > 0 && at >= x.LimitResetsAt {
			patch.LimitHitAt = store.Int(0)
		}
		if err := s.PatchSession(sid, patch); err != nil {
			return err
		}
		if err := confirmReceipts(s, p.Prompt, sid); err != nil {
			return err
		}
		// Other people type on a shared machine: their words aren't the
		// human's corrections.
		if pr := strings.TrimSpace(p.Prompt); !shared && pr != "" && !strings.HasPrefix(pr, "[docket") && correctionRe.MatchString(pr) {
			if err := s.AddCorrection(at, clip(pr, 600), filepath.Base(cwd)); err != nil {
				return err
			}
		}
		_, err := s.ResolveBySession(sid, "the session continued", SrcNotification)
		return err

	case "PermissionRequest":
		return s.PatchSession(sid, store.SessionPatch{PendingPermission: store.Str(describeTool(p.ToolName, p.ToolInput))})

	case "Notification":
		return notification(s, sid, p, base, at, o)

	case "cli.project":
		var pr struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		_ = json.Unmarshal(r.Payload, &pr)
		if shared {
			pr.Description = "" // every machine's agents read descriptions
		}
		_ = s.EnsureProject(store.Slug(pr.Name), clip(oneLine(pr.Description, 200), 200))
		return nil

	case "StopFailure":
		// A subagent's failed turn isn't its session's: the main thread
		// carries on (and a usage limit stops it too, with its own record).
		if p.AgentID == "" {
			patch := store.SessionPatch{State: store.Str("waiting"), WaitingFor: store.Str("error: " + p.Error)}
			if p.Error == "rate_limit" {
				resets := p.ResetsAt
				if resets <= at {
					// From an older docket, or the transcript didn't say:
					// the reset in Claude Code's message, if it's readable.
					resets = usage.ParseResets(p.LastMessage, time.Unix(at, 0))
				}
				// No limit resets more than a week ahead: a later reset (from
				// a shared machine, say) is unknown rather than believed.
				if resets <= at || resets > at+maxLimitAhead {
					resets = 0
				}
				patch.LimitHitAt, patch.LimitResetsAt, patch.LimitKind = store.Int(at), store.Int(resets), store.Str(clip(p.Limit, 60))
				// Stopped by a limit that resets after docket's last nudge,
				// or an hour or more after it: the session got work done in
				// between, so that nudge worked and the count of fruitless
				// ones starts again.
				if x, ok, _ := s.GetSession(sid); ok && x.LimitNudgedAt > 0 && (resets > x.LimitNudgedAt || at >= x.LimitNudgedAt+limitWorked) {
					patch.LimitNudges = store.Int(0)
				}
			}
			if err := s.PatchSession(sid, patch); err != nil {
				return err
			}
		}
		// Only a failure no agent can recover from is the human's business:
		// a usage limit or a flaky API call clears on its own.
		if !criticalErrors[p.Error] {
			return nil
		}
		it := base
		it.ID = ulid.ItemID()
		it.Kind = "health"
		it.Source = SrcFailure
		it.Blocking = true
		it.Urgency = "now"
		it.Project = o.system()
		it.SessionID = "" // one item per machine, not per session
		it.Title = failureTitle(p.Error) + " on " + base.Machine
		it.Body = strings.TrimSpace(firstNonEmpty(p.ErrorDetails, p.LastMessage))
		it.DedupeKey = "stopfail:" + base.Machine + ":" + p.Error
		return upsertHealth(s, it)

	case "Stop":
		patch := store.SessionPatch{State: store.Str("idle"), WaitingFor: store.Str(""), WaitingSince: store.Int(0)}
		if p.AgentID == "" {
			// A turn that finished: no usage limit holds it up any more.
			patch.LimitHitAt, patch.LimitNudges = store.Int(0), store.Int(0)
		}
		if p.LastMessage != "" {
			patch.LastMessage = store.Str(clip(p.LastMessage, 4000))
		}
		if err := s.PatchSession(sid, patch); err != nil {
			return err
		}
		if err := confirmReceipts(s, p.LastMessage, sid); err != nil {
			return err
		}
		// A turn that finished means any earlier failure (an expired login, a
		// billing hold) has cleared on this machine.
		if _, err := s.ResolveBySession(sid, "the session continued", SrcNotification, SrcFailure); err != nil {
			return err
		}
		if r.Machine != "" {
			if _, err := s.ResolveKeyPrefix("stopfail:"+r.Machine+":", "a turn on "+r.Machine+" finished normally"); err != nil {
				return err
			}
			if _, err := s.ResolveKeyPrefix("auth:"+r.Machine+":", "a turn on "+r.Machine+" finished normally"); err != nil {
				return err
			}
		}
		return nil

	case "SessionEnd":
		// An ended session is never nudged to carry on, and one resumed
		// later starts afresh.
		if err := s.PatchSession(sid, store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(at), LimitHitAt: store.Int(0), LimitNudges: store.Int(0)}); err != nil {
			return err
		}
		_, err := s.ResolveBySession(sid, "the session ended", SrcNotification)
		return err

	case "docket.nudge", "backfill.candidate", "PermissionDenied":
		return nil // older versions guessed asks from chat text; ignored now

	case "cli.send":
		if o.Message == nil {
			return nil
		}
		r.SessionID = sid
		return o.Message(r)

	case "docket.receipt":
		var rc struct {
			Nonce string `json:"nonce"`
		}
		_ = json.Unmarshal(r.Payload, &rc)
		if rc.Nonce != "" {
			_, err := s.ConfirmDeliveryBy(rc.Nonce, sid)
			return err
		}
		return nil

	case "cli.idea":
		var p struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(r.Payload, &p)
		if shared && !ideaOn(s, p.ID, r.Machine) {
			return nil
		}
		return ideaRecord(s, r, sid)

	case "session.started":
		return sessionStarted(s, r)

	case "session.stopped":
		return sessionStopped(s, r)

	case "session.trusted":
		return sessionTrusted(s, r)

	case "job.register", "job.beat", "job.done":
		var j struct {
			Name   string `json:"name"`
			Every  int64  `json:"every"`
			Note   string `json:"note"`
			Failed bool   `json:"failed"`
		}
		_ = json.Unmarshal(r.Payload, &j)
		if j.Name == "" {
			return nil
		}
		scope := firstNonEmpty(r.Lead, r.Machine)
		switch r.Event {
		case "job.register":
			return s.JobRegister(store.Job{Scope: scope, Name: j.Name, Machine: r.Machine, SessionID: sid, Lead: r.Lead, Every: j.Every, Note: j.Note}, at)
		case "job.beat":
			return s.JobBeat(scope, j.Name, j.Note, at)
		default:
			return s.JobDone(scope, j.Name, j.Note, j.Failed, at)
		}

	}
	return nil
}

func fileItem(s *store.Store, r record.Record, base store.Item, o Options) error {
	if r.Item == nil || r.Item.ID == "" || strings.TrimSpace(r.Item.Title) == "" {
		return nil
	}
	in := r.Item
	it := base
	it.ID = in.ID
	if !itemIDOK.MatchString(it.ID) { // an id goes into URLs and pages: only a plain one
		sum := sha256.Sum256([]byte(it.ID)) // the same every time, so a resend is the same item
		it.ID = "dk-" + hex.EncodeToString(sum[:])[:12]
	}
	it.Kind = in.Kind
	it.Source = SrcCLI
	it.Title = clip(oneLine(in.Title, 500), 500)
	it.Body = clip(in.Body, 20000)
	it.Options = in.Options
	it.Recommend = in.Recommend
	it.Blocking = in.Blocking
	it.Blocks = in.Blocks
	it.Physical = in.Physical
	it.Due = in.Due
	it.Component = clip(strings.TrimSpace(in.Component), 60)
	it.Place = store.Slug(in.Place)
	it.ExpiresAt = in.Expires
	it.Record = recordLine(in.Record)
	switch in.Urgency {
	case "now", "soon", "normal":
		it.Urgency = in.Urgency
	}
	progress := in.Kind == store.KindProgress
	if progress {
		// A progress entry is a line on the project's timeline: it never asks
		// for the human's attention, so it's logged, not open, and carries
		// nothing that would (urgency, options, a deadline, a key).
		it.Status = store.StatusLogged
		it.Urgency = "normal"
		it.Next = clip(oneLine(in.Next, 300), 300)
		it.Options, it.Recommend, it.Blocking, it.Blocks, it.Physical, it.Due, it.Place, it.ExpiresAt = nil, "", false, "", false, "", "", 0
	}
	explicit := store.Slug(in.Project)
	it.Project = explicit
	if it.Project == "" {
		it.Project = projectFor(s, o, r.Lead, base.Machine, firstNonEmpty(in.Root, base.Cwd))
	}
	shared, foreignID := o.shared(base.Machine), false
	if shared {
		// Every machine's agents read components and places: one line,
		// tags broken, and only in the projects it works on.
		it.Component, it.Place = plain.Label(it.Component, 60), store.Slug(plain.Label(it.Place, 60))
		if !o.mayWork(base.Machine, it.Project) {
			it.Component, it.Place = "", ""
		}
		// An id (or alias) another machine's item has is that item's: this
		// filing gets its own (the same every time, so a resend is one item),
		// and the id it gave stays the other's.
		if s.ItemElsewhere(it.ID, base.Machine) {
			sum := sha256.Sum256([]byte(base.Machine + "\x00" + it.ID))
			it.ID, foreignID = "dk-"+hex.EncodeToString(sum[:])[:12], true
		}
	}
	// What a helper files is its own: its keys are apart from other agents',
	// so it can't change, take over, move or close anything of theirs by
	// filing it again.
	if helper := helperFrom(s, it.SessionID, r); helper != "" {
		if was, ok, err := s.ResolveItem(it.ID); err != nil || ok && (was.SessionID != it.SessionID || was.SessionID == "") {
			return err
		}
		if in.Key != "" && !progress {
			it.DedupeKey = helperKey(helper, it.SessionID, in.Key)
		}
	} else if in.Key != "" && !progress {
		k := o.agentKey(in.Key, base.Machine)
		it.DedupeKey = "key:" + it.Project + ":" + k
		if shared {
			// Filed before keys were scoped by machine: still this item.
			legacy := "key:" + it.Project + ":" + keyNorm(in.Key)
			if _, ok := s.ActiveByKey(it.DedupeKey); !ok {
				if hit, ok := s.ActiveByKey(legacy); ok && hit.Machine == base.Machine {
					it.DedupeKey = legacy
				}
			}
		}
		if hit, ok := s.ActiveByKey(it.DedupeKey); ok {
			// An older docket scoped keys by folder: when that scope happens to
			// be this project's name, the old item is this one; give it the project.
			if hit.Project == "" || hit.Project == store.Unsorted {
				_ = s.ClaimUnsorted(hit.ID, it.Project)
			}
		} else {
			if moved, ok := s.MovedByKey(k, it.Project, it.SessionID, base.Machine); ok {
				// The human moved this item to another project: still the same one.
				it.DedupeKey = moved.DedupeKey
			} else {
				// An item filed with this key before keys were scoped by project
				// (an older docket, or while it had no project) becomes this one.
				s.AdoptLegacyKey(k, base.Machine, it.SessionID, firstNonEmpty(in.Root, base.Cwd), it.Project, it.DedupeKey)
			}
		}
	}
	if it.DedupeKey != "" {
		// The human said items like this aren't worth their time: a re-file
		// within the week is kept for the record but stays out of the queue.
		if when, ok := s.RecentlyNoised(it.DedupeKey, time.Now().Add(-7*24*time.Hour).Unix()); ok {
			// Kept for the record, outside the key (so it can't merge into, or
			// reopen, anything).
			it.Status = "dismissed"
			it.Resolution = "suppressed: --key " + in.Key + " was marked not worth the time on " + time.Unix(when, 0).Format("2006-01-02")
			it.DedupeKey = ""
		}
	}
	id, _, err := s.UpsertItem(it)
	if err != nil {
		return err
	}
	// Bookkeeping is best effort: a failure here must never stop ingest.
	if id != in.ID && !foreignID {
		_ = s.AddAlias(in.ID, id, base.Machine, it.SessionID) // the agent was told in.ID
	}
	if explicit != "" {
		desc := clip(oneLine(in.NewProject, 200), 200)
		if o.shared(base.Machine) {
			desc = "" // every machine's agents read descriptions
		}
		_ = s.EnsureProject(explicit, desc)
		// A project the agent named votes for the folder's default; one the
		// CLI filled in from that default confirms it.
		// A shared machine's folders count only for its own projects: they
		// decide where ideas run and which repository docket clones.
		if in.Root != "" && o.mayWork(base.Machine, explicit) {
			_ = s.LearnDir(base.Machine, in.Root, explicit, in.Explicit)
		}
	}
	// A shared machine's repositories are never cloned (docket clones only
	// from your own machines' remotes), so they aren't recorded.
	if in.Root != "" && in.Remote != "" && !shared {
		_ = s.SetDirRemote(base.Machine, in.Root, in.Remote)
	}
	if in.Idea != "" && !progress && (!o.shared(base.Machine) || ideaOn(s, in.Idea, base.Machine)) {
		if err := linkProposal(s, r, in.Idea, id, it.SessionID, base.Machine); err != nil {
			return err
		}
	}
	if shared {
		in.Evidence = sharedEvidence(s, id, in.Evidence)
	}
	for _, ev := range in.Evidence {
		if progress {
			break
		}
		if err := s.AddEvidence(store.Evidence{SHA256: ev.SHA256, ItemID: id, Name: ev.Name, Mime: ev.Mime, Size: ev.Size}); err != nil {
			return err
		}
	}
	return nil
}

// unknownHelper is a session that says it's a helper, but that docket didn't
// start.
const unknownHelper = "help-unknown"

// helperKey is the key of something a helper filed.
func helperKey(helper, sid, key string) string {
	if helper == unknownHelper { // each is its own
		helper += ":" + sid
	}
	return "help:" + helper + ":" + keyNorm(key)
}

// projectFor picks a project for an item that didn't name one (older
// clients, the shim's fallback records): the lead's project, then the
// deepest mapped folder, then a project named like the folder.
func projectFor(s *store.Store, o Options, lead, machine, dir string) string {
	if lead != "" && o.LeadProject != nil {
		if p := o.LeadProject(lead); p != "" {
			return p
		}
	}
	if dirs, err := s.ProjectDirs(machine); err == nil {
		if p := store.ProjectForDir(dirs, dir); p != "" {
			return p
		}
	}
	if b := store.Slug(filepath.Base(dir)); b != "" {
		if _, ok := s.GetProject(b); ok {
			return b
		}
	}
	return store.Unsorted
}

// keyNorm is the stored form of an agent's --key: at most 200 bytes, cut on
// a character boundary, the same on every path that looks a key up.
func keyNorm(k string) string {
	if len(k) <= 200 {
		return k
	}
	cut := 200
	for cut > 0 && (k[cut]&0xC0) == 0x80 {
		cut--
	}
	return k[:cut]
}

// itemIDOK is a plain item id, like the CLI makes (dk-…).
var itemIDOK = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// humanClosed reports a latest decision that closed the item: the human's
// done, dismissal or "not worth my time", or a stash or Remove that closed it.
func humanClosed(action, prev string) bool {
	switch action {
	case "done", "dismiss", "noise", "unstash":
		return true
	case "stash":
		return prev == "open" || prev == "snoozed" || prev == "maybe"
	}
	return false
}

func active(status string) bool {
	return status == "maybe" || status == "open" || status == "snoozed" || status == "answered"
}

func notification(s *store.Store, sid string, p payload, base store.Item, at int64, o Options) error {
	switch p.NotificationType {
	case "idle_prompt":
		// Finished and waiting for the next prompt: idle, not stuck. But a
		// dialog that's still open (a permission or a question) stays the wait.
		if sess, _, _ := s.GetSession(sid); sess.State == "waiting" && sess.WaitingFor != "" {
			return nil
		}
		return s.PatchSession(sid, store.SessionPatch{State: store.Str("idle"), WaitingFor: store.Str(""), WaitingSince: store.Int(0)})
	case "permission_prompt", "agent_needs_input", "elicitation_dialog", "elicitation_url_dialog":
		what := "your input"
		if p.NotificationType == "permission_prompt" {
			what = "permission"
			if sess, ok, _ := s.GetSession(sid); ok && sess.PendingPermission != "" {
				what = "permission: " + oneLine(sess.PendingPermission, 160)
			}
		}
		patch := store.SessionPatch{State: store.Str("waiting"), WaitingFor: store.Str(what)}
		if sess, _, _ := s.GetSession(sid); sess.WaitingSince == 0 {
			patch.WaitingSince = store.Int(at)
		}
		return s.PatchSession(sid, patch)
	}
	// auth_storage_failure means the sign-in worked but couldn't be saved,
	// not that the machine is signed out.
	if strings.HasPrefix(p.NotificationType, "auth_") && strings.Contains(p.NotificationType, "fail") && p.NotificationType != "auth_storage_failure" {
		it := base
		it.ID = ulid.ItemID()
		it.Kind = "health"
		it.Source = SrcFailure
		it.Blocking = true
		it.Urgency = "now"
		it.Project = o.system()
		it.SessionID = "" // one item per machine, not per session
		it.Title = "Claude Code is signed out on " + base.Machine
		it.Body = p.Message
		// The same sign-in problem as a StopFailure authentication_failed:
		// one item for both.
		it.DedupeKey = "stopfail:" + base.Machine + ":authentication_failed"
		return upsertHealth(s, it)
	}
	return nil
}

// upsertHealth files a machine-level failure unless the human said such
// alerts aren't worth their time this week.
func upsertHealth(s *store.Store, it store.Item) error {
	if _, noised := s.RecentlyNoised(it.DedupeKey, time.Now().Add(-7*24*time.Hour).Unix()); noised {
		return nil
	}
	_, _, err := s.UpsertItem(it)
	return err
}

// confirmReceipts marks deliveries confirmed when their nonce shows up in a
// prompt or message the session saw.
func confirmReceipts(s *store.Store, text, sid string) error {
	for _, m := range nonceRe.FindAllStringSubmatch(text, -1) {
		if _, err := s.ConfirmDeliveryBy(m[2], sid); err != nil {
			return err
		}
	}
	return nil
}

func describeTool(name string, input json.RawMessage) string {
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	if cmd, ok := in["command"].(string); ok && cmd != "" {
		return cmd
	}
	for _, k := range []string{"file_path", "url", "path", "pattern"} {
		if v, ok := in[k].(string); ok && v != "" {
			return name + " " + v
		}
	}
	if len(input) > 0 && string(input) != "null" {
		return name + " " + clip(string(input), 300)
	}
	return firstNonEmpty(name, "a tool call")
}

func failureTitle(code string) string {
	switch code {
	case "authentication_failed", "oauth_org_not_allowed":
		return "Claude Code is signed out or its login expired"
	case "billing_error", "account_on_hold":
		return "Claude account problem: " + strings.ReplaceAll(code, "_", " ")
	case "rate_limit":
		return "Hit a Claude usage limit"
	case "":
		return "A turn failed with an API error"
	}
	return "A turn failed: " + strings.ReplaceAll(code, "_", " ")
}

func parseTS(ts string) int64 {
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		return t.Unix()
	}
	return time.Now().Unix()
}

// lateAnswer is how long after the filing agent got a question that docket
// gave up on it can still answer it: what it adds later is news.
const lateAnswer = 3 * 24 * time.Hour

// answer puts what an agent wrote about an item into the item's
// conversation, under the questions it answers, when that's where it goes:
//   - a helper on this item (an agent docket started to answer questions
//     about it) always writes there;
//   - the agent that filed it does when it was asked something and hasn't
//     answered yet.
//
// An agent only answers questions it's known to have received: what it wrote
// before that, or what another agent wrote, isn't the answer. It reports
// whether the text went there, and the helper that wrote it, if one did.
// Otherwise what the agent wrote is news about the item, for its text.
func answer(s *store.Store, it store.Item, id, sid string, r record.Record, text string) (bool, string, error) {
	helper := helperFrom(s, sid, r)
	if h, ok, _ := s.GetHelper(helper); !ok || h.ItemID != it.ID {
		helper = "" // on another item: here it's like any other agent
	}
	if text == "" {
		return false, helper, nil
	}
	if a, ok := s.GetTalk(id); ok && a.ItemID == it.ID {
		return true, helper, nil // this record was applied before
	}
	talk, err := s.TalkOn(it.ID)
	if err != nil {
		return false, helper, err
	}
	// Who this is: its session, its run, and what each is known to have been.
	keys := []string{sid}
	for _, run := range s.RunsOfSession(sid) {
		keys = append(keys, run.Name)
	}
	if run, ok := ownRun(s, r); ok {
		keys = append(keys, run.Name, run.SessionID)
	}
	via := firstNonEmpty(helper, store.ViaOwn)
	var open, late []store.Talk
	for _, q := range talk {
		if q.Who != "you" || q.Via != via || q.Status == store.AskAnswered {
			continue
		}
		// An agent that doesn't give its session (another CLI) is taken to be
		// the one asked, if it's on that machine.
		unnamed := helper == "" && sid == "" && q.Had != "" && q.Machine == r.Machine
		switch {
		case !q.EverHadBy(keys...) && !unnamed:
		case q.Status != store.AskFailed:
			open = append(open, q)
		case time.Since(time.Unix(max(q.SentAt, q.GotAt), 0)) < lateAnswer:
			late = append(late, q)
		}
	}
	// What it's being asked now comes first. With nothing open, it's the
	// late answer to what docket gave up on.
	qs := open
	if len(qs) == 0 {
		qs = late
	}
	if helper == "" && len(qs) == 0 {
		return false, "", nil
	}
	return true, helper, s.Answer(store.Talk{ID: id, ItemID: it.ID, Via: via, Text: text, SessionID: sid, Machine: r.Machine}, qs)
}

// ownRun is the run a record says it's from, if docket did start it on that
// machine (any session can set DOCKET_RUN).
func ownRun(s *store.Store, r record.Record) (store.Run, bool) {
	run, ok := s.GetRun(r.Env["DOCKET_RUN"])
	return run, ok && run.Machine == r.Machine && run.HelperID == r.Env["DOCKET_HELP"]
}

// helpsWith reports whether r comes from the agent docket started on r's
// machine, by its run there, for item it.
func helpsWith(s *store.Store, r record.Record, it store.Item) bool {
	run, ok := ownRun(s, r)
	if !ok {
		return false
	}
	h, ok, _ := s.GetHelper(run.HelperID)
	return ok && h.ItemID == it.ID
}

// helperFrom is the helper a session is, or "": by the run docket started it
// as, or (resumed by hand, without that) by its session.
func helperFrom(s *store.Store, sid string, r record.Record) string {
	if run, ok := ownRun(s, r); ok {
		return run.HelperID
	}
	for _, run := range s.RunsOfSession(sid) {
		return run.HelperID
	}
	// It says it's one, but docket didn't start it: it can't answer as one,
	// and it can't close anything a helper can't either.
	if store.IsHelper(r.Env["DOCKET_HELP"]) {
		return unknownHelper
	}
	return ""
}

// helperMayClose reports whether a helper can close an item. docket closes
// its own alerts, once what they're about is fixed, and only the human
// decides on a rule, or on anything an email wrote (a reply, or work it led
// docket to propose).
func helperMayClose(it store.Item) bool {
	return it.Source != SrcWatchdog && it.Source != SrcFailure && it.Source != SrcEmail && it.Kind != "rule" && it.Kind != "email"
}

// recordLine is where an item's full version lives, kept as the agent wrote
// it (a path can hold double spaces) on one line. The CLI allows 500
// characters; 2000 bytes holds that many in any script.
func recordLine(s string) string {
	s = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
	return clip(strings.TrimSpace(s), 2000)
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	return clip(s, n)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

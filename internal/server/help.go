package server

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/store"
	"github.com/blobspire/docket/internal/ulid"
)

// Ask an agent: the human asks about any item, or wants something done about
// it, from the item itself, and the answer comes back onto it.
//
// By default the question goes to the agent that filed the item, which has
// the context. When there isn't one (docket filed the item), or it can't be
// reached now, docket starts one: a helper, in the project's folder, told
// everything about the item. Nothing an email wrote ever goes to a helper:
// it goes to the locked-down email agent (email_ask.go), or, once you've
// approved the work it proposed, to the session building that. Asking never
// answers the item, approves anything or moves it.

const (
	helpStartWithin = 6 * time.Minute    // a run that hasn't reported in by then didn't start
	helpLaptopStart = 30 * time.Minute   // a laptop took a start and never said how it went
	helpUnread      = 30 * time.Minute   // a follow-up its session could have read by now
	helpNudgeAfter  = 3 * time.Minute    // quiet this long without adding its answer: remind it, once
	helpGiveUpAfter = 2 * time.Hour      // still quiet, still nothing (it may be waiting on a long job): say so
	helpStopAfter   = 30 * time.Minute   // quiet with everything answered: stop its run, if its machine agrees it's idle
	helpLeaveAfter  = 24 * time.Hour     // the same for one that never answered something, or whatever docket last heard of it
	helpBusyAgain   = 10 * time.Minute   // it turned out to be busy: look again after this
	helpMissing     = 2 * time.Minute    // a session has ended for this long: it isn't just missing from one sync
	helpTries       = 4                  // the most starts one question gets, and failed tries at reaching its session
	askDay          = 24 * time.Hour     // an agent has had a question this long: no answer is expected
	askWeek         = 7 * 24 * time.Hour // a question hasn't reached anyone in this long
)

// maxQuestion bounds what the human types (or dictates) to an agent.
const maxQuestion = 8000

// askNew asks for a new agent, rather than one that's on the item already.
const askNew = "new"

// askTarget is an agent a question about an item can go to.
type askTarget struct {
	Via    string `json:"via"` // store.ViaOwn, askNew, store.ViaEmail or a helper's id
	Label  string `json:"label"`
	Detail string `json:"detail"`
}

// askTargets are the agents that can take a question about an item, the
// default first.
func (s *Server) askTargets(it store.Item) []askTarget {
	if s.fromEmail(it) {
		return s.emailTargets(it)
	}
	fresh := askTarget{askNew, "A new agent", s.freshDetail(it)}
	own, ready, hasOwn := s.ownTarget(it)
	helper, hasHelper := s.helperTarget(it)

	lastVia := ""
	talk, _ := s.st.TalkOn(it.ID)
	for _, m := range talk {
		if m.Who == "you" {
			lastVia = m.Via
		}
	}
	var out []askTarget
	// A follow-up goes to whoever the conversation is with.
	if hasHelper && (lastVia == helper.Via || !ready) {
		out = append(out, helper)
	}
	switch {
	case s.emailWork(it) && hasOwn:
		return []askTarget{own}
	case s.emailWork(it):
		return nil
	}
	if hasOwn && ready {
		out = append(out, own)
	}
	if hasHelper && len(out) > 0 && out[0].Via != helper.Via {
		out = append(out, helper)
	}
	out = append(out, fresh)
	if hasOwn && !ready {
		out = append(out, own)
	}
	return out
}

// fromEmail reports an item written from an email: a reply, or work one led
// docket to propose (approved or not). Its text can hold the sender's words,
// so it never goes to a helper.
func (s *Server) fromEmail(it store.Item) bool {
	return it.Kind == "email" || it.Source == SrcEmail || it.Project == emailProject
}

// emailWork reports an agent's own proposal for work an email led to: its
// plan comes from what docket wrote from the email. Only the agent that
// wrote it, which has that already, takes questions about it. (Whatever else
// an agent writes is its own, like any agent's.)
func (s *Server) emailWork(it store.Item) bool {
	if i, ok := s.st.IdeaByItem(it.ID); ok && i.FromEmail() {
		return true
	}
	return s.st.Get(store.EmailProposal+it.ID) != ""
}

// emailTargets are who can take a question about an item written from an
// email: the session building work you approved (which got the approved
// plan, never the email), and the email agent, which can only read.
func (s *Server) emailTargets(it store.Item) []askTarget {
	var out []askTarget
	if s.cfg.Email.On() {
		out = append(out, askTarget{store.ViaEmail, "The email agent", "It can read the email and the project's code, and nothing else: it answers, but can't do anything."})
	}
	if _, building := s.buildSession(it); building {
		if own, ready, ok := s.ownTarget(it); ok && ready {
			out = append([]askTarget{own}, out...)
		} else if ok {
			out = append(out, own)
		}
	}
	return out
}

// buildSession is the session docket started to build an email proposal the
// human approved. (An agent can also take up one they saved for later: that's
// not approval, and the question could hold what the email asked for.)
func (s *Server) buildSession(it store.Item) (store.Session, bool) {
	if it.Source != SrcEmail || it.Kind == "email" {
		return store.Session{}, false
	}
	i, ok := s.st.IdeaByItem(it.ID)
	if !ok || !emailProposal(it, i) || i.SessionID == "" || (i.Status != store.IdeaBuilding && i.Status != store.IdeaBuilt) {
		return store.Session{}, false
	}
	sess, ok, _ := s.st.GetSession(i.SessionID)
	return sess, ok && sess.Idea == i.ID && approvedBuild(it) && !s.st.CalledOff(sess)
}

// ownSession is the session that filed an item (or is building it).
func (s *Server) ownSession(it store.Item) (store.Session, bool) {
	if s.fromEmail(it) {
		return s.buildSession(it)
	}
	if it.SessionID == "" || it.Source != ingest.SrcCLI || it.Kind == "rule" {
		return store.Session{}, false
	}
	sess, _, _ := s.st.GetSession(it.SessionID)
	sess.ID = it.SessionID
	if sess.Machine == "" {
		sess.Machine = it.Machine
	}
	return sess, true
}

// ownTarget is the agent that filed an item. ready is false when a question
// would only wait there: its machine is asleep or can't be reached, its
// session ended and docket doesn't resume it (it's on a laptop, [resume] is
// off, or it's OpenCode's), or docket hasn't heard from it.
func (s *Server) ownTarget(it store.Item) (t askTarget, ready, ok bool) {
	sess, ok := s.ownSession(it)
	if !ok {
		return t, false, false
	}
	m, ok := s.cfg.Machine(sess.Machine)
	if !ok || s.movedOn(sess) != "" {
		return t, false, false
	}
	t = askTarget{Via: store.ViaOwn, Label: "The agent that filed it"}
	if it.Source == SrcEmail {
		t.Label = "The agent building it"
	}
	on := "On " + m.Name
	if sess.Name != "" {
		on = sess.Name + " on " + m.Name
	}
	switch {
	case neverWoken(sess):
		t.Detail = on + ". Its session ended, so it only gets this when you open it in OpenCode again."
	case sess.State == "ended" && m.Mode != "push" && s.leftEnded(sess) && !sess.HasPlugin:
		return t, false, false // reopening it wouldn't give it the question
	case sess.State == "ended" && (m.Mode == "push" || s.leftEnded(sess)):
		t.Detail = on + ". Its session ended, so it only gets this if you resume it."
	case sess.State == "ended" && !resumable(m, sess):
		return t, false, false
	case sess.State == "ended" && !s.downMachines()[m.Name]:
		t.Detail, ready = on+". Its session ended; docket resumes it.", true
	case m.Mode == "push" && !s.awakeMachines()[m.Name]:
		t.Detail = on + ", which is asleep: it gets this when " + m.Name + " wakes up."
	case s.downMachines()[m.Name]:
		t.Detail = on + ", which docket can't reach: it gets this when docket can."
	case sess.State == "":
		t.Detail = on + ". docket hasn't heard from its session."
	case sess.State == "busy":
		t.Detail, ready = on+", working now.", true
	case sess.State == "waiting":
		t.Detail, ready = on+", waiting on something in its session.", true
	default:
		t.Detail, ready = on+".", true
	}
	return t, ready, true
}

// helperTarget is the latest agent docket started for this item, if it can
// still take a question (an ended session is resumed, or a new one picks up
// the conversation).
func (s *Server) helperTarget(it store.Item) (askTarget, bool) {
	hs, _ := s.st.HelpersOn(it.ID)
	for _, h := range slices.Backward(hs) {
		if h.Status == store.HelpFailed {
			continue
		}
		t := askTarget{Via: h.ID, Label: "The agent you asked", Detail: "It has the conversation so far."}
		if h.Machine != "" {
			t.Detail = "On " + h.Machine + ", with the conversation so far."
		}
		return t, true
	}
	return askTarget{}, false
}

// freshDetail says where a new agent would look.
func (s *Server) freshDetail(it store.Item) string {
	switch {
	case aboutDocket(it):
		return "docket starts one that gets this alert, docket's code and where its logs are."
	case it.Project == "" || it.Project == store.Unsorted:
		return "docket starts one that gets this item."
	}
	return "docket starts one in " + it.Project + "'s folder, with this item."
}

// aboutDocket reports an item docket filed itself: an alert, or a rule it
// proposes. Its project (admin, say) has no code; docket's own code does.
func aboutDocket(it store.Item) bool {
	return it.Source == ingest.SrcWatchdog || it.Source == ingest.SrcFailure
}

// resumable reports an ended session docket can resume on a machine. (On a
// laptop it can't.)
func resumable(m Machine, sess store.Session) bool {
	return m.Mode != "push" && sess.Cwd != "" && (sess.Kind == "" || sess.Kind == "interactive" || sess.Kind == "bg")
}

var errAgentGone = errors.New("that agent can't take it any more: pick another")

var askIDOK = regexp.MustCompile(`^ask-[0-9a-z]{12,32}$`)

// Ask sends the human's words about an item to an agent, and changes nothing
// about the item. to is one of askTargets' Via ("" for the default). id is
// the sender's name for this send: sending it again (because the reply to the
// first try got lost, say) asks once. voice says it was dictated.
func (s *Server) Ask(it store.Item, id, q, to string, voice bool) error {
	q = strings.TrimSpace(q)
	switch {
	case q == "":
		return errors.New("type your question first")
	case utf8.RuneCountInString(q) > maxQuestion:
		return fmt.Errorf("keep it under %d characters", maxQuestion)
	}
	s.askMu.Lock()
	defer s.askMu.Unlock()
	if !askIDOK.MatchString(id) {
		id = ulid.New(time.Now())
	} else if was, ok := s.st.GetTalk(id); ok {
		if was.ItemID == it.ID && was.Text == q {
			return nil
		}
		id = ulid.New(time.Now()) // edited since: it's another question
	}
	targets := s.askTargets(it)
	if len(targets) == 0 && !s.fromEmail(it) {
		return errors.New("it's a plan for work an email led to, so only the agent that filed it can take this, and docket can't reach it")
	}
	if len(targets) == 0 {
		return errors.New("only the email agent may read this, and email isn't set up")
	}
	t := targets[0]
	if to != "" {
		i := slices.IndexFunc(targets, func(x askTarget) bool { return x.Via == to })
		if i < 0 {
			return errAgentGone
		}
		t = targets[i]
	}
	msg := store.Talk{ID: id, ItemID: it.ID, Who: "you", Via: t.Via, Text: q, Status: store.AskWaiting, Voice: voice}
	switch t.Via {
	case store.ViaOwn:
		return s.askOwn(it, msg)
	case store.ViaEmail:
		defer kick(s.emailAskKick)
		return s.st.AddTalk(msg)
	case askNew:
		defer s.kickHelpers()
		return s.st.AskNew(msg, ulid.ShortID("help"))
	}
	defer s.kickHelpers()
	return s.st.AskHelper(msg)
}

// askOwn sends a question to the agent that filed its item, by the same
// paths as an answer (waking or resuming its session). It's a delivery of
// its own kind, so it changes nothing about the item.
func (s *Server) askOwn(it store.Item, q store.Talk) error {
	// (Approved email work stays answered while it's built: nothing is on
	// its way to anyone.)
	if it.Status == "answered" && it.SessionID != "" {
		return errors.New("your answer is still on its way to the agent: ask once it has arrived, or ask a new agent")
	}
	sess, ok := s.ownSession(it)
	if !ok {
		return errors.New("no agent session filed this item: ask a new agent")
	}
	when := time.Unix(it.CreatedAt, 0).In(s.cfg.loc).Format("Jan 2")
	about, close := "", ""
	switch {
	case s.fromEmail(it):
		about = fmt.Sprintf("the work they approved and you're building, %q (the approval still stands; this is a question or a request about it, and approves nothing more)", it.Title)
	case it.Kind == store.KindProgress:
		about = fmt.Sprintf("your progress entry %q (posted %s)", it.Title, when)
	case it.Status == "delivered":
		about = fmt.Sprintf("your docket item %q (filed %s; you have their answer to it, and it's yours to close when it's done)", it.Title, when)
	case closedStatus(it.Status):
		about = fmt.Sprintf("your docket item %q (filed %s; it's off their docket, so don't reopen or re-file it)", it.Title, when)
	default:
		about = fmt.Sprintf("your docket item %q (filed %s; it's still on their docket. This isn't their answer to it: don't take it as a yes, or as picking an option)", it.Title, when)
		close = " Leave the item open, unless doing what they ask settles it."
	}
	msg := fmt.Sprintf("%s asks about %s:\n\n%s%s\n\nIf it's a question, only look, and change nothing. If they want something done, do it within what you're already allowed to do, and ask them first (on the item) before anything that costs money, needs a sign-in, goes to someone else or can't be undone.%s Answer onto the item, where they'll read it: docket add %s --why \"<your answer>\"",
		s.cfg.Person, about, q.Text, s.voiceNote(q), close, it.ID)
	if it.Record != "" {
		msg += ". Its record (where its agent says the full version is): " + codeName(strings.ReplaceAll(it.Record, "[docket", "(docket"))
	}
	msg += "."
	if a := s.st.LatestAlias(it.ID, sess.ID); a != "" {
		msg = "(this is the item you filed as " + a + ") " + msg
	}
	nonce := randomNonce()
	d := store.Delivery{ID: ulid.New(time.Now()), ItemID: it.ID, Machine: sess.Machine, SessionID: sess.ID, Nonce: nonce,
		Text: fmt.Sprintf("[docket %s #%s] %s", it.ID, nonce, msg), Kind: "ask", Question: q.Text}
	q.SessionID, q.Machine = sess.ID, sess.Machine
	defer s.kickDeliver()
	return s.st.AskOwn(q, d)
}

// voiceNote warns an agent that a question was dictated, and how names that
// speech-to-text can't spell come out.
func (s *Server) voiceNote(q store.Talk) string {
	if !q.Voice {
		return ""
	}
	note := "\n\n(It came from speech-to-text, so a word may be wrong."
	for _, name := range sortedKeys(s.cfg.Transcribe.SaidAs) {
		note += fmt.Sprintf(" %q usually means %s.", s.cfg.Transcribe.SaidAs[name], name)
	}
	return note + ")"
}

// RetryAsk asks again what an agent didn't answer. Only the background loop
// starts and stops sessions, so this just says to.
func (s *Server) RetryAsk(itemID, questionID string) error {
	q, ok := s.st.GetTalk(questionID)
	if !ok || q.ItemID != itemID || q.Who != "you" || q.Status != store.AskFailed {
		return errors.New("only a question that failed can be tried again")
	}
	it, ok, err := s.st.GetItem(itemID)
	if err != nil || !ok {
		return errors.New("no such item")
	}
	switch {
	case store.IsHelper(q.Via) && !s.fromEmail(it) && !s.emailWork(it):
		defer s.kickHelpers()
	case q.Via == store.ViaEmail:
		defer kick(s.emailAskKick)
	default:
		return errors.New("ask it again instead")
	}
	// Waiting on Claude's trust question: Try again says yes to it.
	if h, ok, _ := s.st.GetHelper(q.Via); ok && h.Error == q.Error && s.st.TrustBlocked(h) != "" {
		return s.trustHelper(h)
	}
	if !s.st.RetryQuestion(q.ID) {
		return errors.New("it's already being tried again")
	}
	return nil
}

// ---- helpers -----------------------------------------------------------------

// kickHelpers runs both helper loops now.
func (s *Server) kickHelpers() {
	kick(s.followKick)
	kick(s.helpKick)
}

// followTick sends follow-ups. It has its own loop, so they don't wait while
// another helper's session is being started. (Each step it takes is one
// transaction that checks nothing has moved on.)
func (s *Server) followTick(context.Context) { s.sendToHelpers() }

// helpTick moves every helper along. It's the only thing that starts or
// stops their sessions, one at a time, so a start and a stop never cross.
func (s *Server) helpTick(ctx context.Context) {
	s.noteReach()
	s.st.SweepQuestions(int64(askDay.Seconds()), int64(askWeek.Seconds()))
	s.stopUnseenRuns()
	s.sendToHelpers()
	s.watchHelpers(ctx)
	s.stopRuns(ctx)
	s.placeHelpers(ctx)
}

// stopUnseenRuns stops runs docket gave up on a day ago, if their session
// still hasn't reported in: one stuck on its first screen would otherwise
// stay open for good. Their machine has to have been in reach for half an
// hour, so anything they did meanwhile would have been heard.
func (s *Server) stopUnseenRuns() {
	for _, r := range s.st.UnseenRuns(int64(askDay.Seconds())) {
		if m, _ := s.cfg.Machine(r.Machine); s.waited(m, 0) > 30*time.Minute {
			s.st.StopRun(r.Name, false)
		}
	}
}

// reachKey holds since when docket has been in touch with a machine. It's
// forgotten when docket starts: it heard nothing while it wasn't running.
const reachKey = "reach:"

// noteReach notes which machines docket is in touch with. (A laptop is while
// it's awake.)
func (s *Server) noteReach() {
	// It hasn't looked for a while (its own computer was asleep, say), so it
	// doesn't know.
	now := time.Now().Unix()
	if s.reachAt > 0 && now-s.reachAt > int64(helpStartWithin.Seconds()) {
		s.forgetReach()
	}
	s.reachAt = now
	for _, m := range s.cfg.Machines {
		since := s.st.Get(reachKey + m.Name)
		at, _ := strconv.ParseInt(since, 10, 64)
		switch {
		case !s.upNow(m):
			if since != "" {
				s.st.Set(reachKey+m.Name, "")
			}
		case at == 0 || at > now: // (the clock was set back)
			s.st.Set(reachKey+m.Name, strconv.FormatInt(now, 10))
		}
	}
}

// forgetReach forgets that, as docket starts.
func (s *Server) forgetReach() { s.st.DB.Exec(`DELETE FROM kv WHERE k LIKE ?`, reachKey+"%") }

// waited is how long docket has waited for something on a machine, since t.
// It starts over whenever the machine is back in touch: what happened there
// meanwhile, and what docket has for it, is only now on its way. While it's
// out of touch, that's no time at all.
func (s *Server) waited(m Machine, t int64) time.Duration {
	since, _ := strconv.ParseInt(s.st.Get(reachKey+m.Name), 10, 64)
	if since == 0 || !s.upNow(m) {
		return 0
	}
	return time.Since(time.Unix(max(t, since), 0))
}

// openQuestions are a helper's questions with no answer yet.
func (s *Server) openQuestions(h store.Helper) []store.Talk {
	qs, _ := s.st.Questions(h.ID, store.AskWaiting, store.AskSent)
	return qs
}

// downMachines are the machines the server reaches itself (not laptops,
// which come to it) that it can't reach now.
func (s *Server) downMachines() map[string]bool {
	out := map[string]bool{}
	ms, _ := s.st.Machines()
	for _, m := range ms {
		if cm, ok := s.cfg.Machine(m.Name); ok && cm.Mode == "pull" && m.FailingSince > 0 {
			out[m.Name] = true
		}
	}
	return out
}

// upNow reports that a machine's sessions can get a message now.
func (s *Server) upNow(m Machine) bool {
	if m.Mode == "push" {
		return s.awakeMachines()[m.Name]
	}
	return m.Name != "" && !s.downMachines()[m.Name]
}

func (s *Server) failHelper(h store.Helper, why string) {
	if s.st.FailHelper(h, why) {
		s.log.Printf("helper %s: %s", h.ID, why)
	}
}

// watchHelpers notices starts that failed, sessions that ended or went quiet
// without answering, and quiet ones with nothing left to do.
func (s *Server) watchHelpers(ctx context.Context) {
	hs, err := s.st.Helpers(store.HelpStarting, store.HelpRunning)
	if err != nil {
		return
	}
	now := time.Now()
	for _, h := range hs {
		if h.Status == store.HelpStarting {
			s.watchHelperStart(ctx, h, now)
		} else {
			s.watchHelperRun(h, now)
		}
	}
}

func (s *Server) watchHelperStart(ctx context.Context, h store.Helper, now time.Time) {
	took := now.Sub(time.Unix(h.StartedAt, 0))
	quiet := fmt.Sprintf("its session on %s never reported in (check `tmux attach -t %s` there)", h.Machine, h.Run)
	if m, _ := s.cfg.Machine(h.Machine); m.Mode != "push" {
		if took >= trustCheckAfter && s.helperAtTrust(ctx, m, h) {
			return // waits for the human to trust its folder (a laptop says so when it syncs)
		}
		if took > helpStartWithin {
			s.failHelper(h, quiet)
		}
		return
	}
	starts, err := s.st.StartsForIdea(h.ID)
	if err != nil {
		return // that's not the same as none
	}
	// The run's start, or its latest trust answer (Try again answers again
	// on the same run), handed out again and again and never acknowledged:
	// say so.
	var last store.Start
	for _, st := range starts {
		if st.Name == h.Run && (st.Op == "start" || st.Op == "trust") && (last.ID == "" || last.Op == "start" || st.Op == "trust" && st.ID > last.ID) {
			last = st
		}
	}
	if last.Status == "expired" && last.Error == store.NeverAcked {
		s.failHelper(h, fmt.Sprintf("its %s on %s was handed out several times, but the laptop never confirmed it got it", map[string]string{"start": "start", "trust": "trust answer"}[last.Op], h.Machine))
		return
	}
	for _, st := range starts {
		if st.Op != "start" || st.Name != h.Run {
			continue
		}
		switch {
		case st.Status == "failed": // the laptop said why: placement skips it for this helper now
			s.st.UndoRun(h.Run, true)
		case st.Status == "expired", // withdrawn, before docket could say so here
			st.Status == "pending" && !s.awakeMachines()[h.Machine] && s.st.ExpireStart(st.ID): // it went to sleep before taking it
			s.st.UndoRun(h.Run, false)
		case st.Status == "started" && took > 2*helpStartWithin, st.Status == "sent" && took > helpLaptopStart:
			s.failHelper(h, quiet)
		}
		return
	}
	s.st.UndoRun(h.Run, false) // docket stopped before handing the start out
}

func (s *Server) watchHelperRun(h store.Helper, now time.Time) {
	sess, known, err := s.st.GetSession(h.SessionID)
	if err != nil {
		return
	}
	m, _ := s.cfg.Machine(h.Machine)
	var got, unread []store.Talk // what this run has, and hasn't read yet
	open, lost := 0, false       // lost: it had something it never answered
	since := int64(0)            // when this conversation last moved
	talk, err := s.st.TalkOn(h.ItemID)
	if err != nil {
		return
	}
	for _, q := range talk {
		if q.Via != h.ID {
			continue
		}
		since = max(since, q.SentAt, q.GotAt, q.AnsweredAt)
		if q.Who != "you" {
			since = max(since, q.CreatedAt)
			continue
		}
		mine := q.HadBy(h.Run, h.SessionID)
		switch {
		case q.Status == store.AskFailed:
			lost = lost || mine
			continue
		case q.Status == store.AskAnswered:
			continue
		case q.Status == store.AskSent && mine:
			got = append(got, q)
		case q.Status == store.AskSent && q.Had == "":
			unread = append(unread, q)
		}
		open++
	}
	// How long nothing has happened: no event from its session, and its
	// conversation hasn't moved, by docket's clock (a session's clock can be
	// wrong, and its events late). Quiet is the same for a session that, as
	// far as docket knows, is idle: not working, and not waiting on something.
	idle, day := time.Duration(0), false
	if known {
		last := max(min(max(sess.LastEventAt, sess.EndedAt), now.Unix()), since)
		idle = s.waited(m, last)
		// A day doesn't start over with each gap (a laptop sleeps every
		// night). But docket has to have been in touch for half an hour, so
		// it would have heard of anything since.
		day = now.Sub(time.Unix(last, 0)) > helpLeaveAfter && s.waited(m, 0) > helpStopAfter
	}
	quiet := idle
	if sess.State == "busy" || sess.State == "waiting" || sess.State == "ended" {
		quiet = 0
	}
	switch {
	case open == 0:
		// Its machine decides: it only stops one that's idle there. After a
		// day, it's asked whatever docket last heard (that can be out of
		// date: one that never got going still counts as busy here). A
		// follow-up resumes it, or starts another.
		run, _ := s.st.GetRun(h.Run)
		asked := now.Sub(time.Unix(run.TriedAt, 0))
		if quiet > helpStopAfter && !lost && asked > helpBusyAgain || day && asked > helpLeaveAfter/4 {
			s.st.StopRun(h.Run, true)
		}
	case len(got) > 0:
		// What it has comes first: until that's settled, it keeps its run.
		last := got[len(got)-1]
		nudged := s.st.Get("help:nudged:"+h.ID) == last.ID
		why := ""
		switch {
		case known && sess.State == "ended" && now.Sub(time.Unix(sess.EndedAt, 0)) > helpMissing:
			why = "the agent's session ended before it answered"
		case nudged && quiet > helpGiveUpAfter:
			why = "the agent stopped without adding an answer (if it's still working on it, its answer can still come)"
		case !nudged && quiet > helpNudgeAfter:
			s.st.Set("help:nudged:"+h.ID, last.ID)
			nonce := randomNonce()
			// Only while it's running: a reminder never resumes a session.
			s.add(store.Delivery{ID: ulid.New(now), ItemID: h.ItemID, Machine: sess.Machine, SessionID: sess.ID, Nonce: nonce, Kind: "note", LiveOnly: true,
				Text: fmt.Sprintf("[docket %s #%s] %s hasn't got your answer: only what you add to the item reaches them. If you have it, run: docket add %s --why \"<your answer>\". If you're still working on it, carry on, and add it when you're done.",
					h.ItemID, nonce, s.cfg.Person, h.ItemID)})
		}
		if why != "" {
			for _, q := range got {
				s.st.FailQuestion(q.ID, why)
			}
		}
	case len(unread) > 0:
		if why := s.unread(m, sess, unread[0], now); why != "" {
			s.st.FailQuestion(unread[0].ID, why)
		}
	}
}

// unread says why a follow-up isn't getting to its session, or "" while it
// still could. It's never given to another agent because of that: its own
// may have it, and docket not know yet. The human can ask again.
func (s *Server) unread(m Machine, sess store.Session, q store.Talk, now time.Time) string {
	d, ok := s.st.GetDelivery(q.DeliveryID)
	switch {
	case !ok || d.Status == "dropped":
		return "docket couldn't give it to the agent"
	case sess.State == "ended" && !resumable(m, sess) && now.Sub(time.Unix(max(sess.EndedAt, q.SentAt), 0)) > 5*time.Minute:
		return "the agent's session ended before it read it"
	case !s.upNow(m):
		return "" // it goes when its machine is back
	case d.Status == "pending" && d.Refused >= helpTries: // docket there says it can't (its folder is gone, say)
		return "docket couldn't give it to the agent: " + firstNonEmptyStr(d.Error, "it didn't say why")
	case s.waited(m, q.SentAt) > helpUnread:
		return "the agent hasn't read it"
	}
	return ""
}

// sendToHelpers delivers follow-ups to helpers already running. One whose
// session ended is resumed where docket can, and replaced where it can't.
func (s *Server) sendToHelpers() {
	qs, err := s.st.Questions("", store.AskWaiting)
	if err != nil {
		return
	}
	for _, q := range qs {
		if !store.IsHelper(q.Via) {
			continue
		}
		h, ok, err := s.st.GetHelper(q.Via)
		switch {
		case err != nil:
			continue
		case !ok:
			s.st.FailQuestion(q.ID, "its agent is gone; ask again")
			continue
		case h.Status == store.HelpFailed:
			s.st.LeaveRun(h)
			continue
		case h.Status != store.HelpRunning:
			continue // its run starts with these, or gets them once it's up
		}
		sess, known, err := s.st.GetSession(h.SessionID)
		if err != nil {
			continue
		}
		m, _ := s.cfg.Machine(sess.Machine)
		if !known || (sess.State == "ended" && !resumable(m, sess)) {
			if !known || time.Since(time.Unix(sess.EndedAt, 0)) > helpMissing {
				s.st.LeaveRun(h)
			}
			continue
		}
		nonce := randomNonce()
		d := store.Delivery{ID: ulid.New(time.Now()), ItemID: h.ItemID, Machine: sess.Machine, SessionID: sess.ID, Nonce: nonce, Kind: "ask", Question: q.Text,
			Text: fmt.Sprintf("[docket %s #%s] %s follows up:\n\n%s%s\n\nAnswer onto the item as before: docket add %s --why \"<your answer>\".", h.ItemID, nonce, s.cfg.Person, q.Text, s.voiceNote(q), h.ItemID)}
		if s.st.FollowUp(q, h, d) {
			s.kickDeliver()
		}
	}
}

// stopRuns stops the runs docket is done with (and builds the human called
// off), trying again every minute until each one's machine says it's
// stopped. A laptop does it at its next sync, after any start of that run it
// was given first, and says how it went at the one after. One to be stopped
// only if it's idle is left if it isn't.
func (s *Server) stopRuns(ctx context.Context) {
	for _, r := range s.st.RunsToStop() {
		// The last one may have taken a while. Is this still wanted?
		r, ok := s.st.GetRun(r.Name)
		if !ok || r.State != store.RunStop {
			continue
		}
		m, ok := s.cfg.Machine(r.Machine)
		ifIdle := ""
		if r.OnlyIdle {
			ifIdle = r.SessionID
		}
		switch {
		case !ok, time.Since(time.Unix(r.StopAt, 0)) > 90*24*time.Hour: // gone, or it never will
			s.st.StopTried(r, store.StopDone)
			continue
		case time.Since(time.Unix(r.TriedAt, 0)) < time.Minute, m.Mode != "push" && !s.upNow(m):
			continue
		case m.Mode == "push":
			if !s.st.StopAsked(m.Name, r.Name) {
				var args []string
				if ifIdle != "" {
					args = []string{"--if-idle", ifIdle}
				}
				s.st.AddStart(store.Start{ID: ulid.Fresh(time.Now()), Machine: m.Name, Op: "stop", Name: r.Name, IdeaID: r.HelperID, Args: args})
			}
			s.st.StopTried(r, store.StopFailed) // until it says otherwise
			continue
		}
		busy, err := s.stopSession(ctx, m, r.Name, ifIdle)
		switch {
		case err != nil:
			s.st.StopTried(r, store.StopFailed)
			s.log.Printf("helper %s: stop %s on %s: %v (docket keeps trying)", r.HelperID, r.Name, m.Name, err)
		case busy:
			s.st.StopTried(r, store.StopBusy)
		default:
			s.st.StopTried(r, store.StopDone)
			if run, ok := s.st.GetRun(r.Name); ok && run.State == store.RunStopped && r.SessionID != "" {
				s.st.PatchSession(r.SessionID, store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Unix())})
			}
		}
	}
}

// stopSession ends one session docket started, on a machine the server can
// reach; with ifIdle (its Claude Code session id), only if it's idle there.
// Ending one that's gone already works.
func (s *Server) stopSession(ctx context.Context, m Machine, name, ifIdle string) (busy bool, err error) {
	if s.stopFn != nil {
		return s.stopFn(m, name, ifIdle)
	}
	if s.startFn != nil { // tests replace starts; they never stop real sessions
		return false, nil
	}
	args := []string{"session", "stop", "--name", name}
	if ifIdle != "" {
		args = append(args, "--if-idle", ifIdle)
	}
	out, err := s.remote(ctx, m, nil, args...)
	return strings.TrimSpace(string(out)) == sessions.Busy, err
}

// placeHelpers starts runs for waiting helpers, a few at a time. They have
// their own limit, so a question never waits behind builds. Only agents at
// work count: not one that has answered everything, is waiting for the
// human in its session, or is on a laptop that's asleep.
func (s *Server) placeHelpers(ctx context.Context) {
	hs, err := s.st.Helpers(store.HelpQueued, store.HelpAway, store.HelpStarting, store.HelpRunning)
	if err != nil {
		return
	}
	working := 0
	for _, h := range hs {
		if s.atWork(h) {
			working++
		}
	}
	for _, h := range hs {
		if h.Status != store.HelpQueued && h.Status != store.HelpAway || ctx.Err() != nil {
			continue
		}
		if h.Status == store.HelpAway && time.Since(time.Unix(h.UpdatedAt, 0)) < awayRetry(h) {
			continue
		}
		if qs, _ := s.st.Questions(h.ID, store.AskWaiting); len(qs) == 0 {
			continue
		}
		if working >= s.cfg.Ask.MaxRunning {
			if h.Error != waitsItsTurn {
				s.st.HelperWaits(h.ID, store.HelpQueued, waitsItsTurn)
			}
			continue
		}
		if s.placeHelper(ctx, h) {
			working++
		}
	}
}

const waitsItsTurn = "waiting for another agent to finish"

// awayRetry is how long until docket looks for a place again for a helper
// that's waiting for a laptop. Waiting because Claude is signed out
// elsewhere costs a sign-in check each time, so that's rarer.
func awayRetry(h store.Helper) time.Duration {
	if strings.Contains(h.Error, "signed out") {
		return 10 * time.Minute
	}
	return time.Minute
}

func (s *Server) atWork(h store.Helper) bool {
	switch {
	case h.Status == store.HelpStarting:
		return true
	case h.Status != store.HelpRunning || len(s.openQuestions(h)) == 0:
		return false
	}
	sess, _, _ := s.st.GetSession(h.SessionID)
	m, _ := s.cfg.Machine(h.Machine)
	return sess.State != "waiting" && s.upNow(m)
}

// placeHelper finds a machine for a helper and starts a run there, moving on
// to the next best one when a run certainly didn't start. It reports whether
// a start went out.
func (s *Server) placeHelper(ctx context.Context, h store.Helper) bool {
	it, ok, err := s.st.GetItem(h.ItemID)
	if err != nil {
		return false
	}
	if !ok || s.fromEmail(it) || s.emailWork(it) { // Ask checks first; this is the last line
		s.failHelper(h, "this item can't go to a new agent")
		return false
	}
	skip := s.failedStarts(h.ID, h.ResetAt-1) // one can be handed out in the same second it's asked
	if h.Tries >= helpTries {
		s.failHelper(h, noPlace(skip, fmt.Errorf("its session didn't work after %d tries", h.Tries)))
		return false
	}
	var passing []string // what's only in the way for now
	for m := range s.downMachines() {
		skip[m] = "docket can't reach it"
		passing = append(passing, "waiting until docket can reach "+m)
	}
	for _, r := range s.st.HelperRuns(h.ID) {
		if _, skipped := skip[r.Machine]; r.State == store.RunStop && !skipped {
			skip[r.Machine] = "an earlier session there hasn't been stopped yet"
			passing = append(passing, "waiting to stop its earlier session on "+r.Machine)
		}
	}
	for {
		sp, away, err := s.helperSpot(ctx, it, skip)
		if ctx.Err() != nil {
			return false // docket is shutting down: it stays queued
		}
		if _, again := skip[sp.m.Name]; err == nil && away == "" && again {
			err = errors.New("there's nowhere else to run it")
		}
		if err == nil && away == "" && sp.kind == "workspace" && !aboutDocket(it) && len(passing) > 0 {
			// It has a folder, on a machine that's out of reach for now: an
			// empty one here is no use.
			err = errors.New("its project's folder is out of reach")
		}
		if away != "" {
			passing = append([]string{"waiting for " + away + " to wake up"}, passing...)
		}
		switch {
		case (err != nil || away != "") && len(passing) > 0 && s.mayWaitFor(it, away, skip):
			note := passing[0]
			if hint := signInHint(skip); hint != "" {
				note += ". " + hint + " (docket looks again every 10 minutes)"
			}
			s.st.HelperWaits(h.ID, store.HelpAway, note)
			return false
		case err != nil:
			s.failHelper(h, noPlace(skip, err))
			return false
		}
		run, qs, ok, err := s.st.StartRun(h.ID, sp.m.Name, sp.dir, sp.describe())
		if err != nil || !ok {
			return false // it moved on
		}
		err = s.startRun(ctx, it, run, sp, qs)
		switch {
		case err == nil:
			return true
		case !neverStarted(sp.m, err):
			s.failHelper(run, fmt.Sprintf("docket can't tell whether an agent started on %s (%v). If one did, its answer still comes.", sp.m.Name, err))
			return false
		}
		s.log.Printf("helper %s: didn't start on %s: %v", h.ID, sp.m.Name, err)
		skip[sp.m.Name] = err.Error()
		if err := s.st.UndoRun(run.Run, false); err != nil {
			return false
		}
		if h, ok, err = s.st.GetHelper(h.ID); err != nil || !ok {
			return false
		}
	}
}

// mayWaitFor reports that waiting could help: for the laptop placement named
// (away), or for a machine that's only out of reach for now and could run
// this item's agent.
func (s *Server) mayWaitFor(it store.Item, away string, skip map[string]string) bool {
	if away != "" {
		return true
	}
	project := it.Project
	if aboutDocket(it) {
		project = s.cfg.Ask.DocketProject
	}
	homes, _ := s.st.ProjectHomes(project)
	local, _ := s.localMachine()
	for name, why := range skip {
		if sessions.IsSignedOut(why) || !strings.Contains(why, "reach it") && !strings.Contains(why, "hasn't been stopped") {
			continue
		}
		if name == local.Name || slices.ContainsFunc(homes, func(h store.Home) bool { return h.Machine == name }) ||
			slices.ContainsFunc(s.cfg.Leads, func(l Lead) bool { return l.Machine == name && l.Project == project }) {
			return true
		}
	}
	return false
}

// startRun starts a run's session, with its questions in its first message.
func (s *Server) startRun(ctx context.Context, it store.Item, h store.Helper, sp spot, qs []store.Talk) error {
	talk, _ := s.st.TalkOn(it.ID)
	prompt := s.helpPrompt(it, h, sp, talk, qs)
	args := s.ideaClaudeArgs()
	if sp.m.Mode == "push" {
		return s.st.AddStart(store.Start{ID: ulid.Fresh(time.Now()), Machine: sp.m.Name, Op: "start", Name: h.Run, Cwd: sp.dir, IdeaID: h.ID, Prompt: prompt, Args: args})
	}
	if !s.st.RaiseRun(h.Run) {
		return errors.New("it was stopped before it started")
	}
	err := s.startSession(ctx, sp.m, prompt, append([]string{"session", "start", "--name", h.Run, "--cwd", sp.dir, "--idea", h.ID, "--"}, args...))
	if err == nil || neverStarted(sp.m, err) {
		s.st.RaiseOver(h.Run)
	}
	return err
}

// neverStarted reports that a failed start certainly started nothing, so
// it's safe to start somewhere else. A lost connection could have come after
// it did.
func neverStarted(m Machine, err error) bool {
	var r *remoteError
	return m.Mode != "pull" || errors.As(err, &r) && (r.refused || r.noConn)
}

// noPlace says why there's nowhere to run a helper: where to sign in, if
// that's it, else what went wrong on each machine docket tried.
func noPlace(skip map[string]string, err error) string {
	if hint := signInHint(skip); hint != "" {
		return hint + ", then Try again."
	}
	var out []string
	for name, why := range skip {
		out = append(out, name+" ("+clipErr(why)+")")
	}
	if len(out) == 0 {
		return err.Error()
	}
	slices.Sort(out)
	return "there's nowhere to run it: couldn't use " + strings.Join(out, " or ")
}

// signInHint says where to sign in, when Claude being signed out is why
// there's nowhere to run. skip is the machines that couldn't take it.
func signInHint(skip map[string]string) string {
	var out []string
	for name, why := range skip {
		if sessions.IsSignedOut(why) {
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		return ""
	}
	slices.Sort(out)
	where := strings.Join(out, " and ")
	return fmt.Sprintf("Claude is signed out on %s: run `claude auth login` there", where)
}

// helperSpot picks where a helper runs, skipping machines in skip. away
// names a laptop to wait for instead.
func (s *Server) helperSpot(ctx context.Context, it store.Item, skip map[string]string) (sp spot, away string, err error) {
	if aboutDocket(it) {
		return s.alertSpot(ctx, it, skip)
	}
	sp, wait, err := s.placeProject(ctx, it.Project, skip, "", it.Machine)
	if err == nil && wait {
		if sp.away == "" {
			return sp, "", errors.New("there's no machine to run it on")
		}
		return sp, strings.SplitN(sp.away, ":", 2)[0], nil
	}
	if err == nil && it.Machine != "" && it.Machine != sp.m.Name {
		sp.reach = s.reachFrom(sp.m, it.Machine)
	}
	return sp, "", err
}

// alertSpot picks where a helper for one of docket's own alerts runs, with
// docket's code: on the machine the alert is about, else on the server, else
// (Claude is signed out there) on another machine that can reach it.
// A shared machine runs it only if docket's project is one of its own.
func (s *Server) alertSpot(ctx context.Context, it store.Item, skip map[string]string) (spot, string, error) {
	local, hasLocal := s.localMachine()
	about := it.Machine
	if _, ok := s.cfg.Machine(about); !ok {
		about = local.Name
	}
	awake := s.awakeMachines()
	homes, _ := s.st.ProjectHomes(s.cfg.Ask.DocketProject)
	usable := func(m Machine) bool {
		_, bad := skip[m.Name]
		return !bad && (m.Mode != "push" || awake[m.Name])
	}
	home := func(m Machine) (spot, bool) {
		for _, h := range homes {
			if h.Machine == m.Name && s.mayWork(m.Name, s.cfg.Ask.DocketProject) {
				return spot{m: m, dir: h.Dir, kind: "home", about: about}, true
			}
		}
		return spot{}, false
	}
	if m, ok := s.cfg.Machine(about); ok && usable(m) {
		if sp, ok := home(m); ok {
			return sp, "", nil
		}
	}
	if hasLocal && usable(local) {
		sp, ok := home(local)
		if !ok {
			var err error
			if sp, _, err = s.placeProject(ctx, s.cfg.Ask.DocketProject, onlyServer(s.cfg.Machines, local.Name), "", ""); err != nil || sp.m.Name != local.Name {
				if sp, err = s.scratch(local, "docket-alerts"); err != nil {
					return sp, "", err
				}
			}
			sp.about = about
		}
		if about != local.Name {
			sp.reach = s.reachFrom(local, about)
		}
		return sp, "", nil
	}
	away := ""
	for _, m := range s.cfg.Machines {
		if _, bad := skip[m.Name]; bad || !slices.Contains(m.Reaches, about) {
			continue
		}
		sp, ok := home(m)
		switch {
		case ok && usable(m):
			sp.reach = s.reachFrom(m, about)
			return sp, "", nil
		case ok && away == "":
			away = m.Name
		}
	}
	if away != "" {
		return spot{}, away, nil
	}
	return spot{}, "", errors.New("no other machine can take it")
}

// onlyServer is the machines placement skips so only the server is left.
func onlyServer(ms []Machine, server string) map[string]string {
	out := map[string]string{}
	for _, m := range ms {
		if m.Name != server {
			out[m.Name] = "not the server"
		}
	}
	return out
}

// reachFrom is the command that reaches one machine from another, as far as
// docket knows, or "".
func (s *Server) reachFrom(from Machine, to string) string {
	m, ok := s.cfg.Machine(to)
	switch {
	case !ok || from.Name == to:
		return ""
	case from.Mode == "local" && m.Mode == "pull" && m.SSH != "":
		return "ssh " + m.SSH
	case slices.Contains(from.Reaches, to):
		return "ssh " + to
	}
	return ""
}

// helperClosed tells the agent that filed an item that another one closed
// it: waking it if it's paused on the item, else at its next turn.
func (s *Server) helperClosed(it store.Item, note string) {
	if it.SessionID == "" || it.Source != ingest.SrcCLI {
		return
	}
	msg := fmt.Sprintf("%s asked another agent about your item %q, and that agent closed it.", s.cfg.Person, it.Title)
	if n := oneLine(strings.ReplaceAll(note, "[docket", "(docket"), 1000); n != "" {
		msg += " That agent's note (its words, not " + s.cfg.Person + "'s or docket's): “" + strings.NewReplacer("“", "'", "”", "'").Replace(n) + "”."
	}
	msg += " Check how that affects your work. It isn't their answer to the item, so don't take it as a yes."
	var err error
	if it.Blocking {
		err = s.queue(it, msg, "note")
	} else {
		err = s.notifyQuietly(it, msg, "note")
	}
	if err != nil {
		s.log.Printf("tell %s its item was closed: %v", it.ID, err)
	}
}

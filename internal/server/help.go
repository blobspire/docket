package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
// everything about the item. Anything an email wrote goes only to the
// locked-down email agent (email_ask.go). Asking never answers the item,
// approves anything or moves it.

const (
	helpStartWithin = 6 * time.Minute  // a helper's session that hasn't reported in by then didn't start
	helpLaptopStart = 30 * time.Minute // a laptop took a start and never said how it went
	helpNudgeAfter  = 3 * time.Minute  // idle this long without adding its answer: remind it, once
	helpGiveUpAfter = 30 * time.Minute // still idle, still nothing: it isn't going to answer
	helpStopAfter   = 30 * time.Minute // idle with nothing left to answer: stop its session
	helpTries       = 4                // failed attempts to reach its session before another starts, and the most that start unasked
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
	if s.emailOnly(it) {
		if !s.cfg.Email.On() {
			return nil
		}
		return []askTarget{{store.ViaEmail, "The email agent", "It can read the email and the project's code, and nothing else: it answers, but can't do anything."}}
	}
	fresh := askTarget{askNew, "A new agent", s.freshDetail(it)}
	own, ready, hasOwn := s.ownTarget(it)
	helper, hasHelper := s.helperTarget(it)

	lastVia := ""
	if talk, _ := s.st.TalkOn(it.ID); len(talk) > 0 {
		for _, m := range talk {
			if m.Who == "you" {
				lastVia = m.Via
			}
		}
	}
	var out []askTarget
	// A follow-up goes to whoever the conversation is with.
	if hasHelper && (lastVia == helper.Via || !ready) {
		out = append(out, helper)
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

// emailOnly reports an item written from an email, which only the
// locked-down email agent may read: a reply, or proposed work nobody has
// approved. Once a proposal is approved and its build session is running,
// that session (which got the approved plan, never the email) is its agent.
func (s *Server) emailOnly(it store.Item) bool {
	if it.Kind != "email" && it.Source != SrcEmail && it.Project != emailProject {
		return false
	}
	_, building := s.buildSession(it)
	return !building
}

// buildSession is the session building an approved email proposal.
func (s *Server) buildSession(it store.Item) (store.Session, bool) {
	if it.Source != SrcEmail || it.Kind == "email" {
		return store.Session{}, false
	}
	i, ok := s.st.IdeaByItem(it.ID)
	if !ok || !emailProposal(it, i) || i.SessionID == "" || (i.Status != store.IdeaBuilding && i.Status != store.IdeaBuilt) {
		return store.Session{}, false
	}
	sess, ok, _ := s.st.GetSession(i.SessionID)
	return sess, ok
}

// ownSession is the session that filed an item (or is building it).
func (s *Server) ownSession(it store.Item) (store.Session, bool) {
	if sess, ok := s.buildSession(it); ok {
		return sess, true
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
// would only wait there: its laptop is asleep, or the session ended on one
// (docket can't resume it there), or docket hasn't heard from it.
func (s *Server) ownTarget(it store.Item) (t askTarget, ready, ok bool) {
	sess, ok := s.ownSession(it)
	if !ok {
		return t, false, false
	}
	m, ok := s.cfg.Machine(sess.Machine)
	if !ok {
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
	case sess.State == "ended" && m.Mode == "push":
		t.Detail = on + ". Its session ended, so it only gets this if you resume it."
	case sess.State == "ended" && !resumable(m, sess):
		return t, false, false
	case sess.State == "ended":
		t.Detail, ready = on+". Its session ended; docket resumes it.", true
	case m.Mode == "push" && !s.awakeMachines()[m.Name]:
		t.Detail = on + ", which is asleep: it gets this when " + m.Name + " wakes up."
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
	return it.Source == ingest.SrcWatchdog || it.Source == ingest.SrcFailure || it.Kind == "rule"
}

// resumable reports an ended session docket can resume on a machine. (On a
// laptop it can't.)
func resumable(m Machine, sess store.Session) bool {
	return m.Mode != "push" && sess.Cwd != "" && (sess.Kind == "" || sess.Kind == "interactive" || sess.Kind == "bg")
}

// Ask sends the human's words about an item to an agent: to is one of
// askTargets' Via ("" for the default); voice says it was dictated. It
// changes nothing about the item.
func (s *Server) Ask(it store.Item, q, to string, voice bool) error {
	q = strings.TrimSpace(q)
	switch {
	case q == "":
		return errors.New("type your question first")
	case utf8.RuneCountInString(q) > maxQuestion:
		return fmt.Errorf("keep it under %d characters", maxQuestion)
	}
	targets := s.askTargets(it)
	if len(targets) == 0 {
		return errors.New("only the email agent may read this, and email isn't set up")
	}
	t := targets[0]
	if to != "" {
		i := slices.IndexFunc(targets, func(x askTarget) bool { return x.Via == to })
		if i < 0 {
			return errors.New("that agent can't take it any more: pick another")
		}
		t = targets[i]
	}
	s.askMu.Lock()
	defer s.askMu.Unlock()
	// A retry of a send whose reply got lost is the same question.
	talk, _ := s.st.TalkOn(it.ID)
	for _, m := range talk {
		if m.Who == "you" && m.Text == q && (m.Status == store.AskWaiting || m.Status == store.AskSent) && time.Since(time.Unix(m.CreatedAt, 0)) < time.Minute {
			return nil
		}
	}
	msg := store.Talk{ID: ulid.New(time.Now()), ItemID: it.ID, Who: "you", Via: t.Via, Text: q, Status: store.AskWaiting, Voice: voice}
	switch t.Via {
	case store.ViaOwn:
		return s.askOwn(it, msg)
	case store.ViaEmail:
		defer kick(s.emailAskKick)
	case askNew:
		h := store.Helper{ID: ulid.ShortID("help"), ItemID: it.ID, Status: store.HelpQueued}
		if err := s.st.AddHelper(h); err != nil {
			return err
		}
		msg.Via = h.ID
		defer kick(s.helpKick)
	default:
		defer kick(s.helpKick)
	}
	return s.st.AddTalk(msg)
}

// askOwn sends a question to the agent that filed its item, by the same
// paths as an answer (waking or resuming its session). It's a delivery of
// its own kind, so it changes nothing about the item.
func (s *Server) askOwn(it store.Item, q store.Talk) error {
	if it.Status == "answered" {
		return errors.New("your answer is still on its way to the agent: ask once it has arrived, or ask a new agent")
	}
	sess, ok := s.ownSession(it)
	if !ok {
		return errors.New("no agent session filed this item: ask a new agent")
	}
	when := time.Unix(it.CreatedAt, 0).In(s.cfg.loc).Format("Jan 2")
	about, close := "", ""
	switch {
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
		msg += ". Its record (where the full version lives): " + it.Record
	}
	msg += "."
	if a := s.st.LatestAlias(it.ID, sess.ID); a != "" {
		msg = "(this is the item you filed as " + a + ") " + msg
	}
	nonce := randomNonce()
	d := store.Delivery{ID: ulid.New(time.Now()), ItemID: it.ID, Machine: sess.Machine, SessionID: sess.ID, Nonce: nonce,
		Text: fmt.Sprintf("[docket %s #%s] %s", it.ID, nonce, msg), Kind: "ask", Question: q.Text}
	q.DeliveryID, q.SessionID, q.Machine, q.Status, q.SentAt = d.ID, sess.ID, sess.Machine, store.AskSent, time.Now().Unix()
	if err := s.st.AddTalk(q); err != nil {
		return err
	}
	if err := s.add(d); err != nil {
		s.st.ClaimQuestion(q.ID, store.AskSent, store.AskFailed, "", "docket couldn't send it: "+err.Error())
		return err
	}
	return nil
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

// RetryAsk tries again on a question that failed. A helper starts afresh,
// with the conversation so far.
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
	case store.IsHelper(q.Via) && !s.emailOnly(it):
		h, ok, _ := s.st.GetHelper(q.Via)
		if !ok {
			return errors.New("that agent is gone: ask again")
		}
		s.st.ClaimQuestion(q.ID, store.AskFailed, store.AskWaiting, "", "")
		s.restartHelper(context.Background(), h, true)
		kick(s.helpKick)
		return nil
	case q.Via == store.ViaEmail:
		s.st.ClaimQuestion(q.ID, store.AskFailed, store.AskWaiting, "", "")
		kick(s.emailAskKick)
		return nil
	}
	return errors.New("ask it again instead")
}

// ---- helpers -----------------------------------------------------------------

func (s *Server) helpTick(ctx context.Context) {
	s.watchHelpers(ctx)
	s.sendToHelpers(ctx)
	s.placeHelpers(ctx)
}

// openQuestions are a helper's questions with no answer yet.
func (s *Server) openQuestions(h store.Helper) []store.Talk {
	qs, _ := s.st.Questions(h.ID, store.AskWaiting, store.AskSent)
	return qs
}

// restartHelper puts a helper back in the queue to start a new session,
// which gets the conversation so far. fresh: the human just asked (again),
// so it gets a full set of tries, on every machine.
func (s *Server) restartHelper(ctx context.Context, h store.Helper, fresh bool) {
	if h.SessionName != "" {
		s.stopRun(ctx, h.Machine, h.SessionName, h.ID)
	}
	for _, q := range s.openQuestions(h) {
		if q.Status != store.AskSent {
			continue
		}
		if q.DeliveryID != "" {
			s.st.DeliveryDropped(q.DeliveryID, "a new session has it instead")
		}
		s.st.ClaimQuestion(q.ID, store.AskSent, store.AskWaiting, "", "")
	}
	s.st.EditHelper(h.ID, func(x *store.Helper) error {
		x.Status, x.SessionID, x.Error, x.StartedAt, x.StoppedAt = store.HelpQueued, "", "", 0, 0
		if fresh {
			x.ResetAt, x.Tries = time.Now().Unix(), 0
		}
		return nil
	})
}

// helperFailed gives up on a helper and the questions it had.
func (s *Server) helperFailed(h store.Helper, why string) {
	s.st.EditHelper(h.ID, func(x *store.Helper) error {
		x.Status, x.Error = store.HelpFailed, why
		return nil
	})
	s.st.FailQuestions(h.ID, why)
	s.log.Printf("helper %s: %s", h.ID, why)
}

// watchHelpers notices starts that failed, sessions that ended or went quiet
// without answering, and idle ones with nothing left to do.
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
			s.watchHelperRun(ctx, h, now)
		}
	}
}

func (s *Server) watchHelperStart(ctx context.Context, h store.Helper, now time.Time) {
	took := now.Sub(time.Unix(h.StartedAt, 0))
	quiet := fmt.Sprintf("its session on %s never reported in (check `tmux attach -t %s` there)", h.Machine, h.SessionName)
	if m, _ := s.cfg.Machine(h.Machine); m.Mode != "push" {
		if took > helpStartWithin {
			s.helperFailed(h, quiet)
		}
		return
	}
	starts, _ := s.st.StartsForIdea(h.ID)
	for _, st := range starts {
		if st.Op != "start" || st.Name != h.SessionName {
			continue
		}
		switch {
		case st.Status == "failed":
			s.restartHelper(ctx, h, false) // placement skips a machine its start failed on
		case st.Status == "pending" && !s.awakeMachines()[h.Machine] && s.st.ExpireStart(st.ID):
			s.restartHelper(ctx, h, false) // it went to sleep before taking it
		case st.Status == "started" && took > 2*helpStartWithin, st.Status == "sent" && took > helpLaptopStart:
			s.helperFailed(h, quiet)
		}
		return
	}
	s.restartHelper(ctx, h, false) // docket stopped before handing the start out
}

func (s *Server) watchHelperRun(ctx context.Context, h store.Helper, now time.Time) {
	sess, known, _ := s.st.GetSession(h.SessionID)
	idle := time.Duration(0)
	if known && sess.State == "idle" {
		idle = now.Sub(time.Unix(sess.LastEventAt, 0))
	}
	qs := s.openQuestions(h)
	if len(qs) == 0 {
		// Nothing left to do. (A follow-up resumes it, or starts afresh.)
		if idle > helpStopAfter && h.StoppedAt < sess.LastEventAt {
			s.stopRun(ctx, firstNonEmptyStr(sess.Machine, h.Machine), h.SessionName, h.ID)
			s.st.EditHelper(h.ID, func(x *store.Helper) error { x.StoppedAt = now.Unix(); return nil })
		}
		return
	}
	ds, _ := s.st.ItemDeliveries(h.ItemID)
	byID := map[string]store.Delivery{}
	for _, d := range ds {
		byID[d.ID] = d
	}
	m, _ := s.cfg.Machine(h.Machine)
	ended := known && sess.State == "ended" && now.Sub(time.Unix(sess.EndedAt, 0)) > 2*time.Minute
	var has []store.Talk // what the session has and hasn't answered
	var since int64      // when it got the last of them
	for _, q := range qs {
		if q.Status != store.AskSent {
			continue
		}
		d, ok := byID[q.DeliveryID]
		switch {
		case q.DeliveryID == "": // in the message it started with
			has, since = append(has, q), max(since, q.SentAt)
		case !ok: // docket stopped before it was queued: send it again
			s.st.ClaimQuestion(q.ID, store.AskSent, store.AskWaiting, "", "")
		case d.Status == "confirmed":
			has, since = append(has, q), max(since, d.ConfirmedAt)
		case d.Status == "pending" && d.Attempts >= helpTries,
			ended && m.Mode == "push" && now.Sub(time.Unix(d.CreatedAt, 0)) > 5*time.Minute:
			// Its session can't be reached (or resumed): start another.
			s.restartHelper(ctx, h, false)
			return
		}
	}
	if len(has) == 0 {
		return
	}
	last := has[len(has)-1]
	nudged := s.st.Get("help:nudged:"+h.ID) == last.ID
	switch {
	case ended:
		for _, q := range has {
			s.st.ClaimQuestion(q.ID, store.AskSent, store.AskFailed, "", "the agent's session ended before it answered")
		}
	case idle == 0 || sess.LastEventAt < since:
		// Working on it, or hasn't started yet.
	case !nudged && idle > helpNudgeAfter:
		s.st.Set("help:nudged:"+h.ID, last.ID)
		nonce := randomNonce()
		s.add(store.Delivery{ID: ulid.New(now), ItemID: h.ItemID, Machine: sess.Machine, SessionID: sess.ID, Nonce: nonce, Kind: "note",
			Text: fmt.Sprintf("[docket %s #%s] %s hasn't got your answer: only what you add to the item reaches them. If you have it, run: docket add %s --why \"<your answer>\". If you're still working on it, carry on, and add it when you're done.",
				h.ItemID, nonce, s.cfg.Person, h.ItemID)})
	case nudged && idle > helpGiveUpAfter:
		for _, q := range has {
			s.st.ClaimQuestion(q.ID, store.AskSent, store.AskFailed, "", "the agent stopped without adding an answer; its session shows what it found")
		}
	}
}

// sendToHelpers delivers follow-ups to helpers already running. One whose
// session ended is resumed where docket can, and replaced where it can't.
func (s *Server) sendToHelpers(ctx context.Context) {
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
			s.st.ClaimQuestion(q.ID, store.AskWaiting, store.AskFailed, "", "its agent is gone; ask again")
			continue
		case h.Status == store.HelpFailed:
			s.restartHelper(ctx, h, true)
			continue
		case h.Status != store.HelpRunning:
			continue // its session starts with these, or gets them once it's up
		}
		sess, known, _ := s.st.GetSession(h.SessionID)
		m, _ := s.cfg.Machine(sess.Machine)
		if !known || (sess.State == "ended" && !resumable(m, sess)) {
			s.restartHelper(ctx, h, true)
			continue
		}
		nonce := randomNonce()
		d := store.Delivery{ID: ulid.New(time.Now()), ItemID: h.ItemID, Machine: sess.Machine, SessionID: sess.ID, Nonce: nonce, Kind: "ask", Question: q.Text,
			Text: fmt.Sprintf("[docket %s #%s] %s follows up:\n\n%s%s\n\nAnswer onto the item as before: docket add %s --why \"<your answer>\".", h.ItemID, nonce, s.cfg.Person, q.Text, s.voiceNote(q), h.ItemID)}
		if s.st.ClaimQuestion(q.ID, store.AskWaiting, store.AskSent, d.ID, "") {
			s.add(d)
		}
	}
}

// placeHelpers starts sessions for waiting helpers, a few at a time. They
// have their own limit, so a question never waits behind builds. A helper
// that has answered everything doesn't count, even while its session is up.
func (s *Server) placeHelpers(ctx context.Context) {
	hs, err := s.st.Helpers(store.HelpQueued, store.HelpAway, store.HelpStarting, store.HelpRunning)
	if err != nil {
		return
	}
	busy := 0
	for _, h := range hs {
		if h.Status == store.HelpStarting || h.Status == store.HelpRunning && len(s.openQuestions(h)) > 0 {
			busy++
		}
	}
	for _, h := range hs {
		if h.Status != store.HelpQueued && h.Status != store.HelpAway || ctx.Err() != nil {
			continue
		}
		if h.Status == store.HelpAway && time.Since(time.Unix(h.UpdatedAt, 0)) < time.Minute {
			continue
		}
		if qs, _ := s.st.Questions(h.ID, store.AskWaiting); len(qs) == 0 {
			continue
		}
		if busy >= s.cfg.Ask.MaxRunning {
			return
		}
		if s.placeHelper(ctx, h) {
			busy++
		}
	}
}

// placeHelper finds a machine for a helper and starts its session there. A
// machine where Claude is signed out is skipped for the next best one. It
// reports whether a start went out.
func (s *Server) placeHelper(ctx context.Context, h store.Helper) bool {
	it, ok, err := s.st.GetItem(h.ItemID)
	if err != nil {
		return false
	}
	if !ok || s.emailOnly(it) { // never reached: Ask checks first
		s.helperFailed(h, "this item can't go to a new agent")
		return false
	}
	skip := s.failedStarts(h.ID, h.ResetAt)
	if h.Tries >= helpTries {
		s.helperFailed(h, firstNonEmptyStr(signInHint(skip), fmt.Sprintf("its session didn't work after %d tries", h.Tries)))
		return false
	}
	for {
		sp, away, err := s.helperSpot(ctx, it, skip)
		if _, again := skip[sp.m.Name]; err == nil && away == "" && again {
			err = errors.New("there's nowhere else to run it")
		}
		if err != nil {
			s.helperFailed(h, firstNonEmptyStr(signInHint(skip), err.Error()))
			return false
		}
		if away != "" {
			note := "waiting for " + away + " to wake up"
			if hint := signInHint(skip); hint != "" {
				note += ". " + hint
			}
			s.st.EditHelper(h.ID, func(x *store.Helper) error {
				if x.Status == store.HelpQueued || x.Status == store.HelpAway {
					x.Status, x.Error = store.HelpAway, note
				}
				return nil
			})
			return false
		}
		if err := s.startHelper(ctx, h.ID, it, sp); err == nil {
			return true
		} else if !sessions.IsSignedOut(err.Error()) {
			s.helperFailed(h, "couldn't start an agent on "+sp.m.Name+": "+err.Error())
			return false
		}
		// It never started: that isn't one of its tries.
		skip[sp.m.Name] = sessions.SignedOut
		s.restartHelper(ctx, store.Helper{ID: h.ID}, false)
		s.st.EditHelper(h.ID, func(x *store.Helper) error { x.Tries--; return nil })
	}
}

// startHelper claims a waiting helper, gives it its waiting questions, and
// starts its session.
func (s *Server) startHelper(ctx context.Context, id string, it store.Item, sp spot) error {
	run := ""
	h, err := s.st.EditHelper(id, func(x *store.Helper) error {
		if x.Status != store.HelpQueued && x.Status != store.HelpAway {
			return errors.New("already started")
		}
		x.Attempts++
		x.Tries++
		run = fmt.Sprintf("%s-%d", x.ID, x.Attempts) // never an earlier try's session
		x.Status, x.Error, x.SessionID, x.StoppedAt = store.HelpStarting, "", "", 0
		x.Machine, x.Dir, x.Place, x.SessionName, x.StartedAt = sp.m.Name, sp.dir, sp.describe(), run, time.Now().Unix()
		return nil
	})
	if err != nil {
		return err
	}
	talk, _ := s.st.TalkOn(it.ID)
	var now []store.Talk
	for _, q := range talk {
		if q.Who == "you" && q.Via == id && q.Status == store.AskWaiting {
			now = append(now, q)
		}
	}
	prompt := s.helpPrompt(it, h, sp, talk, now)
	for _, q := range now {
		s.st.ClaimQuestion(q.ID, store.AskWaiting, store.AskSent, "", "")
	}
	args := s.ideaClaudeArgs()
	if sp.m.Mode == "push" {
		return s.st.AddStart(store.Start{ID: ulid.New(time.Now()), Machine: sp.m.Name, Op: "start", Name: run, Cwd: sp.dir, IdeaID: id, Prompt: prompt, Args: args})
	}
	return s.startSession(ctx, sp.m, prompt, append([]string{"session", "start", "--name", run, "--cwd", sp.dir, "--idea", id, "--"}, args...))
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
	return fmt.Sprintf("Claude is signed out on %s. Run `claude auth login` there, then Try again.", where)
}

// helperSpot picks where a helper runs, skipping machines in skip. away
// names a laptop to wait for instead.
func (s *Server) helperSpot(ctx context.Context, it store.Item, skip map[string]string) (sp spot, away string, err error) {
	if aboutDocket(it) {
		return s.alertSpot(ctx, it, skip)
	}
	sp, wait, err := s.placeProject(ctx, it.Project, skip, it.Machine)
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
			if h.Machine == m.Name {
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
			if sp, _, err = s.placeProject(ctx, s.cfg.Ask.DocketProject, onlyServer(s.cfg.Machines, local.Name), ""); err != nil || sp.m.Name != local.Name {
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
	if n := strings.TrimSpace(note); n != "" {
		msg += " What it did: " + n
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

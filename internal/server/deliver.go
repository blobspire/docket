package server

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/mailbox"
	"github.com/blobspire/docket/internal/store"
	"github.com/blobspire/docket/internal/ulid"
)

// How long a sent delivery may go unconfirmed before it is resent or retried
// another way.
const unconfirmedAfter = 3 * time.Minute

// undoHold is how long a delivery carrying the human's decision (an answer,
// a hand-off, a "marked done", a "not worth my time") waits before it goes
// out. The queue shows it as on its way at once, but an Undo in that time
// withdraws it before the agent ever sees it: a misclick costs nothing. The
// web UI's toast offers Undo on these for a second less (heldUndoMs in
// app.js), so an Undo from it reaches the server in time unless the round
// trip takes over a second.
const undoHold = 6 * time.Second

// Action is a decision the human made on an item in the queue.
type Action struct {
	Kind    string // approve | decline | choose | answer | handoff | done | dismiss | noise | snooze | stash | unstash | reopen | reclassify | undo | ask | ask-retry
	Text    string // optional comment / free-form answer / the human's "not worth it" note
	Option  int    // for choose: index into item.Options
	Label   string // for choose: the option as the page showed it ("" skips the check)
	Asked   string // for an answer's words: what the item asked when they were typed ("" skips the check)
	Until   time.Time
	Project string // for reclassify
	Urgency string // for reclassify
	To      string // for ask: which agent (askTarget.Via; "" for the default). For ask-retry: the question
	ID      string // for ask: the sender's name for this send, so sending it again asks once
	// For undo: only if this is still the latest decision (0: whatever is).
	Decision int64
	// reopening: an undo that's part of Reopen, which takes back your
	// approval: it doesn't bring back what a stash or close put away.
	reopening bool
}

// changedError refuses an answer to something the item doesn't ask any more.
type changedError struct {
	msg  string
	asks string // what it asks now (whatItAsks)
}

func (e changedError) Error() string { return e.msg }

// Decide applies the human's action to an item and, when the agent should
// hear about it, queues a delivery to the session that filed it. docket only
// relays decisions the human actually made here; it never decides itself.
func (s *Server) Decide(id string, a Action) error {
	_, err := s.DecideLogged(id, a)
	return err
}

// DecideLogged is Decide, and also returns the id of the last decision it
// logged (0: none), so the page's Undo takes back this action and no other.
func (s *Server) DecideLogged(id string, a Action) (int64, error) {
	before, _, _ := s.st.GetItem(id)
	var undoing int64 // the decision an undo takes back
	if a.Kind == "undo" {
		undoing, _, _, _ = s.st.TopDecision(id)
	}
	var logged []int64
	err := s.decide(s.st.Logging(&logged), id, a)
	if err == nil && before.ID != "" {
		err = s.ideaDecided(before, a, undoing) // a proposal's idea follows what was decided
		s.emailDecided(before, a)               // and an email reply's thread does too
		if err != nil {
			s.log.Printf("item %s: %s: its idea: %v", before.ID, a.Kind, err)
			err = fmt.Errorf("that's recorded, but docket couldn't update its idea, so a build could still be running (%w). Undo or reopen this, then do it again", err)
		}
	}
	if err != nil || len(logged) == 0 {
		return 0, err
	}
	return logged[len(logged)-1], nil
}

// decide applies a. st is the store handle that logs its decisions.
func (s *Server) decide(st *store.Store, id string, a Action) error {
	it, ok, err := s.st.GetItem(id)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("no such item")
	}
	defer s.st.Bump()
	// A question, or something the human wants done, goes to an agent and
	// leaves the item where it is.
	switch a.Kind {
	case "ask":
		return s.Ask(it, a.ID, a.Text, a.To, false)
	case "ask-retry":
		return s.RetryAsk(it.ID, a.To)
	}
	// A progress entry needs nothing from the human: they can ask about it,
	// or say it wasn't worth posting.
	if it.Status == store.StatusLogged && a.Kind != "noise" && a.Kind != "undo" {
		return errors.New("a progress entry needs nothing from you: ask the agent about it, or mark it not worth your time")
	}
	// A closed item can only be reopened, undone, or kept on (or taken off)
	// the Stash; acting on it again would quietly reopen it, and moving it
	// would put a move between the close and the Reopen that undoes it.
	// One whose answer reached its agent can still take a follow-up, or be
	// closed.
	switch it.Status {
	case "done", "dismissed", "expired":
		if a.Kind == "reopen" {
			return s.reopen(st, it)
		}
		if a.Kind != "undo" && a.Kind != "stash" && a.Kind != "unstash" {
			return errors.New("this item is already closed; reopen it to act on it again")
		}
	case "delivered":
		switch a.Kind {
		case "undo", "reclassify", "answer", "done", "dismiss", "stash", "unstash", "reopen":
		default:
			return errors.New("your answer has reached the agent; send a follow-up, or mark it done")
		}
	case "answered":
		// Its answer is still on the way: a second one (a double press, a
		// second tab) would reach the agent twice. Nor can it be snoozed: it
		// would wake as open, asking for an answer it already has.
		switch a.Kind {
		case "approve", "decline", "choose", "answer", "handoff":
			return errors.New("you've already answered this; the answer is on its way to the agent")
		case "snooze":
			return errors.New("its answer is on its way to the agent; dismiss it to take it off the list")
		}
	}
	// The agent can change what it asks while the human is answering: an
	// option is only ever the one they saw, and their words only go to the
	// question they typed them for.
	if slices.Contains([]string{"approve", "decline", "choose", "answer", "handoff"}, a.Kind) {
		files, err := s.st.Evidence(it.ID)
		if err != nil {
			return err
		}
		asks := whatItAsks(it, files)
		if a.Kind == "choose" && a.Label != "" && a.Option >= 0 && a.Option < len(it.Options) &&
			!slices.Equal(strings.Fields(a.Label), strings.Fields(it.Options[a.Option])) {
			return changedError{"the options changed since you opened this: look again, then choose", asks}
		}
		if a.Text != "" && a.Asked != "" && a.Asked != asks {
			return changedError{"this changed after you typed your reply: look it over, then send it again", asks}
		}
	}
	switch a.Kind {
	case "done", "dismiss":
		// A watchdog condition that still holds would re-open the moment it's
		// dismissed: hide it for a day instead. It closes on its own when the
		// condition clears.
		// The same goes for a machine whose login is still failing.
		if a.Kind == "dismiss" && (it.Source == ingest.SrcWatchdog || it.Source == ingest.SrcFailure) && it.Kind != "rule" {
			return st.Snooze(id, time.Now().Add(24*time.Hour).Unix())
		}
		status := map[string]string{"done": "done", "dismiss": "dismissed"}[a.Kind]
		handed, reached := s.handOffState(it)
		if err := st.SetStatus(id, status, a.Text, a.Kind); err != nil {
			return err
		}
		if handed {
			return s.closeHandOff(it, a.Kind, a.Text, st.LastLogged(), reached)
		}
		if a.Kind == "done" {
			return s.tellDone(it, a.Text)
		}
		return nil
	case "stash":
		if it.Kind == "rule" {
			return errors.New("approve or reject a rule; it can't be stashed")
		}
		if (it.Source == ingest.SrcWatchdog || it.Source == ingest.SrcFailure) && !closedStatus(it.Status) {
			return errors.New("docket closes this itself once it clears; snooze or dismiss it instead")
		}
		closed, err := st.Stash(id)
		if err != nil || !closed {
			return err
		}
		return s.tellDone(it, "")
	case "unstash":
		// Remove closes it too: a hand-off it closes is closed as Done is.
		handed, reached := s.handOffState(it)
		if err := st.Unstash(id, true); err != nil || !handed {
			return err
		}
		return s.closeHandOff(it, "done", "", st.LastLogged(), reached)
	case "noise":
		return s.noise(st, it, strings.TrimSpace(a.Text))
	case "snooze":
		return st.Snooze(id, a.Until.Unix())
	case "reopen":
		return s.reopen(st, it)
	case "reclassify":
		p, u := store.Slug(a.Project), a.Urgency
		if _, ok := urgencyRank[u]; u != "" && !ok {
			return errors.New("urgency must be now, soon or normal")
		}
		if a.Project != "" && p == "" {
			return fmt.Errorf("%q isn't a usable project name: use letters, digits and dashes", a.Project)
		}
		if p == projectName(it) {
			p = "" // where it already is: nothing to move
		}
		if p == store.Unsorted {
			return errors.New(`"unsorted" is where items without a project land; pick a project`)
		}
		if p != "" {
			s.st.EnsureProject(p, "")
		}
		return st.Reclassify(id, p, u)
	case "undo":
		// What the decision being undone already told the agent.
		_, _, _, dts := s.st.TopDecision(id)
		sentNoise, sentDone, loudDone := false, false, false
		if ds, _ := s.st.ItemDeliveries(id); len(ds) > 0 {
			for _, d := range ds {
				if (d.Status != "sent" && d.Status != "confirmed") || d.CreatedAt < dts {
					continue // still queued (the undo withdraws it), dropped, or older
				}
				sentNoise = sentNoise || d.Kind == "noise" || (d.Kind == "" && d.LiveOnly && strings.Contains(d.Text, store.NoiseMark))
				if d.Kind == "done" || (d.Kind == "" && (strings.Contains(d.Text, doneMark) || strings.Contains(d.Text, "marked this done:"))) {
					sentDone, loudDone = true, loudDone || !d.LiveOnly
				}
			}
		}
		// If the agent closed it too since the human's close, undoing theirs
		// leaves the agent's (it's finished; waiting on it again would wait
		// for nothing): agentToo.
		action, agentToo, err := s.st.UndoAuto(id, a.Decision)
		if err != nil {
			return err
		}
		// A rule's approval (or rejection) wrote its row in the rules table;
		// undoing it makes it a proposal again, so agents stop getting it.
		if it.Kind == "rule" && (action == "approve" || action == "decline") { // an edited rule is logged as approve
			if err := s.st.DeleteRule(id); err != nil {
				return err
			}
			s.rulesChanged()
		}
		if agentToo {
			if action == "noise" {
				s.rulesChanged()
			}
			return nil
		}
		if action == "noise" {
			s.rulesChanged()
			if sentNoise && !sentDone {
				if now, _, _ := s.st.GetItem(id); now.Status == store.StatusLogged {
					return s.notifyQuietly(it, fmt.Sprintf("%s took back the \"not worth my time\" on your progress entry %q: it's back on the timeline.", s.cfg.Person, it.Title), "note")
				}
				return s.notifyQuietly(it, fmt.Sprintf("%s took back the \"not worth my time\" on %q: it's open again.", s.cfg.Person, it.Title), "note")
			}
		}
		closes := action == "done" || action == "dismiss" || action == "noise" || action == "unstash"
		if closes {
			s.kickDeliver() // a hand-off the close withdrew goes out after all
		}
		if (closes || action == "stash") && sentDone {
			now, _, _ := s.st.GetItem(id)
			if now.Status == "open" {
				msg := fmt.Sprintf("%s reopened %q: it isn't done after all, and it's open again.", s.cfg.Person, it.Title)
				if loudDone { // the done woke it: so does this
					return s.queue(it, msg, "note")
				}
				return s.notifyQuietly(it, msg, "note")
			}
			if handed, _ := s.handOffState(now); handed { // the hand-off stands again
				return s.queue(it, fmt.Sprintf("%s "+tookBack+": %q is handed back to you after all, so carry on with it, and close it with docket done when you're through.", s.cfg.Person, it.Title), "note")
			}
		}
		return nil
	}

	if it.Kind == "rule" {
		return s.decideRule(st, it, a)
	}

	// A work proposal docket filed from an email has no session behind it:
	// Build it (or Save for later) is recorded here, and ideaDecided queues
	// the build session.
	if i, ok := s.st.IdeaByItem(it.ID); ok && emailProposal(it, i) && it.Kind == "ask" {
		switch a.Kind {
		case "choose":
			if a.Option < 0 || a.Option >= len(it.Options) {
				return errors.New("no such option")
			}
			return st.SetAnswer(id, "Chose: "+it.Options[a.Option]+"."+comment(a.Text), "choose")
		case "approve":
			return st.SetAnswer(id, "Approved."+comment(a.Text), "approve")
		}
		return errors.New("choose Build it or Save for later")
	}
	// Answers that go back to the agent.
	if it.SessionID == "" {
		return errors.New("this item has no session to answer")
	}
	var answer string
	logged := a.Kind
	switch a.Kind {
	case "handoff":
		if !canHandOff(it) {
			return errors.New("only a task or an issue an agent filed can be handed back to it")
		}
		// Logged as an approval: it is one (the human's go-ahead), and undo,
		// delivery and the closing note already treat approvals as answers.
		answer, logged = s.handOffText(it, a.Text), "approve"
	case "approve":
		answer = "Approved." + comment(a.Text)
	case "decline":
		answer = "Declined: don't do this." + comment(a.Text)
	case "choose":
		if a.Option < 0 || a.Option >= len(it.Options) {
			return errors.New("no such option")
		}
		answer = "Chose: " + it.Options[a.Option] + "." + comment(a.Text)
	case "answer":
		if strings.TrimSpace(a.Text) == "" {
			return errors.New("the answer is empty")
		}
		answer = strings.TrimSpace(a.Text)
	default:
		return fmt.Errorf("unknown action %q", a.Kind)
	}
	if err := st.SetAnswer(id, answer, logged); err != nil {
		return err
	}
	return s.queue(it, fmt.Sprintf("%s's answer to %q %s %s", s.cfg.Person, it.Title, store.AnswerMark, answer), "answer")
}

// handOffMark starts the answer a hand-off sends, so the docket can tell it
// from a reply.
const handOffMark = "Handed back to you:"

// canHandOff reports an item the agent that filed it could be asked to do
// itself: a task or an issue it filed from a session docket can reach. One
// filed with a place or as physical needs the human there in person (the
// agent said so), so it's never offered back.
func canHandOff(it store.Item) bool {
	return (it.Kind == "human_task" || it.Kind == "issue") && it.SessionID != "" && it.Source == ingest.SrcCLI &&
		it.Place == "" && !it.Physical
}

// handOffText is what the agent hears when the human hands its item back:
// their go-ahead (within what they typed with it, which comes first), the
// limits of it, and how to close the item.
func (s *Server) handOffText(it store.Item, note string) string {
	p := s.cfg.Person
	how, within := "", ""
	if n := strings.Join(strings.Fields(note), " "); n != "" {
		how, within = fmt.Sprintf(", as %s says here: “%s”", p, n), " within that"
	}
	return fmt.Sprintf("%s do it yourself%s. This is %s's go-ahead for every step it takes%s, including steps outside this repository "+
		"(another machine, a service's config, a restart). If one step truly needs %s (a password or sudo, money, signing in, "+
		"sending something as them, anything physical), do everything else and file just that step as a new item. "+
		"Either way, close this one when you're through: docket done %s --why \"<what you did, and anything you filed for what's left>\".",
		handOffMark, how, p, within, p, it.ID)
}

// handOffState reports whether an item waiting on its agent was handed
// back to it (a hand-off on its way or delivered, whatever was said after
// it), and whether a hand-off reached, or may have reached, the agent.
func (s *Server) handOffState(it store.Item) (handed, reached bool) {
	if it.Status != "answered" && it.Status != "delivered" {
		return false, false
	}
	ds, _ := s.st.ItemDeliveries(it.ID)
	for _, d := range ds {
		if d.Kind != "answer" || !strings.Contains(d.Text, handOffMark) {
			continue
		}
		switch d.Status {
		case "pending":
			handed = true
		case "sent", "confirmed":
			handed, reached = true, true
		}
	}
	return handed, reached
}

// closeHandOff is the human closing a task they had handed back to its
// agent (done: they did it themselves; dismiss or noise: it isn't wanted).
// What's still on its way to the agent is withdrawn, and undoing the close
// (decision did) sends it after all. An agent that has, or may have, the
// hand-off is told at once to stop, unless its session has ended since.
func (s *Server) closeHandOff(it store.Item, kind, note string, did int64, reached bool) error {
	if err := s.st.WithdrawAnswers(it.ID, did, "the item was closed before it went out"); err != nil {
		return err
	}
	if !reached {
		return nil
	}
	if sess, ok, _ := s.st.GetSession(it.SessionID); ok && sess.State == "ended" && !s.handOffUnread(it.ID) {
		return nil // nothing is working on it; resuming it to say so would waste a turn
	}
	return s.queue(it, s.stopText(it, kind, note), "done")
}

// tookBack marks the message that a close's undo sends after its stop.
const tookBack = "took that back"

// handedBack marks a stop message (stopText).
const handedBack = "which they had handed back to you"

// handOffUnread reports a hand-off that went out to the session's mailbox
// and wasn't confirmed: an ended session reads it when it next starts.
func (s *Server) handOffUnread(itemID string) bool {
	ds, _ := s.st.ItemDeliveries(itemID)
	for _, d := range ds {
		if d.Kind == "answer" && strings.Contains(d.Text, handOffMark) && d.Status == "sent" && d.Method == "mailbox" {
			return true
		}
	}
	return false
}

// stopText tells an agent that the task handed back to it was closed.
func (s *Server) stopText(it store.Item, kind, note string) string {
	p := s.cfg.Person
	msg := fmt.Sprintf("%s %s %q, "+handedBack+": they've done it themselves. Stop working on it, and don't redo any of it; there's nothing to close.", p, doneMark, it.Title)
	if kind != "done" {
		msg = fmt.Sprintf("%s dismissed %q, "+handedBack+": they don't want it done. Stop working on it; there's nothing to close. If you already changed something for it, tell them what.", p, it.Title)
	}
	if n := strings.TrimSpace(note); n != "" {
		msg += " Their note: " + n
	}
	return msg
}

// markSent records that d went out by method. One withdrawn meanwhile (the
// deliverer had it in hand when the item was closed) went out all the same:
// if it was a hand-off, the agent is told to stop, as the close would have.
func (s *Server) markSent(d store.Delivery, method string) {
	// Withdrawn by the human's close (an agent's close withdraws with no
	// decision: it's done with the task), whether or not its receipt beat
	// this here.
	withdrawn, err := s.st.DeliverySent(d.ID, method)
	if err != nil || !withdrawn || d.Kind != "answer" || !strings.Contains(d.Text, handOffMark) {
		return
	}
	it, ok, _ := s.st.GetItem(d.ItemID)
	if !ok || !closedStatus(it.Status) {
		return
	}
	kind, _ := s.st.ClosingDecision(it.ID) // past a stash of the closed item
	note := ""
	switch kind {
	case "unstash", "stash":
		kind = "done" // Remove, or a stash that closed it, closes as Done does
	case "done":
		note = it.Resolution
	}
	s.queue(it, s.stopText(it, kind, note), "done")
}

// handOffNote is the human's note in a hand-off's answer, if they typed one.
func handOffNote(answer string) string {
	_, rest, ok := strings.Cut(answer, " says here: “")
	if !ok {
		return ""
	}
	end := strings.LastIndex(rest, "”. This is ")
	if end < 0 {
		return ""
	}
	return rest[:end]
}

func comment(t string) string {
	if t = strings.TrimSpace(t); t != "" {
		return " " + t
	}
	return ""
}

// reopenChecked runs, in tests, between reopen's key check and its first
// change.
var reopenChecked func()

// mailboxTrying runs, in tests, once a mailbox delivery has started going
// out (the last point a close can withdraw it before it's sent).
var mailboxTrying func()

// reopen puts an item back on the docket: off the Stash, and open again if
// it was closed. A close the human made here is undone, with everything it
// set off (a queued "marked done", a noise mark and its note, an expiry, a
// rule's approval); one an agent or docket made is reopened.
func (s *Server) reopen(st *store.Store, it store.Item) error {
	// One the key's re-filing would refuse is refused before anything
	// changes (the Stash, the close).
	if closedStatus(it.Status) && s.st.ReopenCollides(it) {
		return errors.New("can't reopen: an open item with the same key has been filed since")
	}
	if reopenChecked != nil {
		reopenChecked()
	}
	stashed, undid := it.StashedAt > 0, false
	// Peel the Stash off the top of the log, one undo at a time, so each
	// restores what it changed: a Remove, a stash that only kept the item, or
	// the stash that closed it (which reopens it, taking back its note).
	for i := 0; i < 1000; i++ {
		did, top, prev, _ := s.st.TopDecision(it.ID)
		if top != "stash" && top != "unstash" {
			break
		}
		if err := s.Decide(it.ID, Action{Kind: "undo", Decision: did, reopening: true}); err != nil {
			return err
		}
		undid = true
		if top == "stash" && (prev == "open" || prev == "snoozed" || prev == "maybe") {
			break // that stash was the close
		}
	}
	if err := s.st.DropStash(it.ID); err != nil { // anything an older docket left behind
		return err
	}
	var err error
	if it, _, err = s.st.GetItem(it.ID); err != nil {
		return err
	}
	if !closedStatus(it.Status) {
		if stashed || undid {
			return s.st.Touch(it.ID) // back under "Waiting on agents" for a day
		}
		return errors.New("this item is still open")
	}
	agentToo := false
	switch did, d, _, _ := s.st.TopDecision(it.ID); {
	case d == "done", d == "dismiss", d == "noise", d == "expire",
		it.Kind == "rule" && (d == "approve" || d == "decline"):
		if err := s.Decide(it.ID, Action{Kind: "undo", Decision: did, reopening: true}); err != nil {
			return err
		}
		// Still closed: the agent closed it too, and the undo left it closed
		// by the agent; reopening it reopens that (below).
		if it, _, err = s.st.GetItem(it.ID); err != nil || !closedStatus(it.Status) {
			return err
		}
		agentToo = true
	}
	if err := st.Reopen(it.ID); err != nil {
		// The agent closed it after the check above, and what it reopens to
		// now collides: say what happened rather than only refuse.
		if agentToo && strings.Contains(err.Error(), "same key") {
			return errors.New("the agent closed it meanwhile, so your close is undone and it stays closed by the agent; " + err.Error())
		}
		return err
	}
	// The agent closed it; the human says it still needs something.
	if it.Status == "done" && it.Source == ingest.SrcCLI && it.SessionID != "" {
		who := "you"
		if s.st.Get(store.ClosedBy+it.ID) != "" {
			who = "another agent"
		}
		return s.notifyQuietly(it, fmt.Sprintf("%s reopened %q, which %s closed: it still needs something. It's open again.", s.cfg.Person, it.Title, who), "note")
	}
	return nil
}

func closedStatus(st string) bool { return st == "done" || st == "dismissed" || st == "expired" }

// doneMark is in every "marked done" message to an agent, so an undo can
// tell one apart from the other notes it sends.
const doneMark = store.DoneMark

// tellDone lets the agent that filed an item know the human marked it done,
// so it doesn't keep waiting on it or file it again. An agent paused on a
// task only the human can do is told straight away (resuming it if need be);
// any other is told quietly, at its next turn, if its session is still
// running. One that already has the human's answer needs nothing more, and
// docket's own items have no agent to tell.
func (s *Server) tellDone(it store.Item, note string) error {
	if it.SessionID == "" || it.Source != ingest.SrcCLI || (it.Status != "open" && it.Status != "snoozed") {
		return nil
	}
	if it.Kind == "human_task" || it.Kind == "blocker" {
		return s.queue(it, fmt.Sprintf("%s %s %q.%s", s.cfg.Person, doneMark, it.Title, comment(note)), "done")
	}
	loud := it.Blocking // the agent is paused on it: tell it now, waking it
	var msg string
	switch it.Kind {
	case "review", "fyi":
		msg = fmt.Sprintf("%s %s %q: they've looked at it, and nothing more is needed on it.", s.cfg.Person, doneMark, it.Title)
	case "ask", "approval":
		msg = fmt.Sprintf("%s %s %q without choosing an answer. They may have handled it themselves; don't take it as a yes.", s.cfg.Person, doneMark, it.Title)
	default:
		msg = fmt.Sprintf("%s %s %q.", s.cfg.Person, doneMark, it.Title)
	}
	if n := strings.TrimSpace(note); n != "" {
		msg += " Their note: " + n
	}
	if loud {
		return s.queue(it, msg, "done")
	}
	return s.notifyQuietly(it, msg, "done")
}

// noise is the human saying an item wasn't worth their time. It leaves the
// queue, the note goes to the agent that filed it (only if that session is
// still running, and without waking it), and every agent sees it in the
// feedback section of rules.md from then on.
func (s *Server) noise(st *store.Store, it store.Item, note string) error {
	progress := it.Status == store.StatusLogged
	if it.Status != "open" && it.Status != "snoozed" && it.Status != "answered" && it.Status != "maybe" && !progress {
		return errors.New("this item is already closed")
	}
	res := "Not worth " + s.cfg.Person + "'s time"
	if note != "" {
		res += ": " + note
	}
	handed, reached := s.handOffState(it)
	if err := st.SetStatusWith(it.ID, "dismissed", res, "noise", note); err != nil {
		return err
	}
	s.rulesChanged()
	if it.SessionID == "" || it.Source != ingest.SrcCLI {
		return nil
	}
	if handed { // a task handed back to it: it mustn't go on with it
		if err := s.closeHandOff(it, "noise", "", st.LastLogged(), reached); err != nil {
			return err
		}
	}
	msg := fmt.Sprintf("%s marked your docket item %q as not worth their time", s.cfg.Person, it.Title)
	if note != "" {
		msg += ". Their note: " + note
	}
	if progress {
		msg = fmt.Sprintf("%s marked your progress entry %q as not worth their time", s.cfg.Person, it.Title)
		if note != "" {
			msg += ". Their note: " + note
		}
		msg += ". Post progress only when you finish a major stage (a phase done, a result in, a change of direction), not for routine steps."
	} else {
		msg += ". It's closed; don't re-file it. File fewer items like this: keep docket for what really needs " + s.cfg.Person + ", and mention smaller things in chat instead."
	}
	return s.notifyQuietly(it, msg, "noise")
}

// notifyQuietly tells the session that filed an item something it should
// know at its next turn, without waking it, and only if it's still running.
func (s *Server) notifyQuietly(it store.Item, msg, kind string) error {
	nonce := randomNonce()
	// A re-filed item keeps its first id; say which id this agent was told.
	if a := s.st.LatestAlias(it.ID, it.SessionID); a != "" {
		msg = "(this is the item you filed as " + a + ") " + msg
	}
	return s.add(store.Delivery{ID: ulid.New(time.Now()), ItemID: it.ID, Machine: it.Machine, SessionID: it.SessionID, Nonce: nonce,
		Text: fmt.Sprintf("[docket %s #%s] %s", it.ID, nonce, msg), LiveOnly: true, Quiet: true, Kind: kind})
}

// queue creates a delivery of text to the item's session and kicks the deliverer.
func (s *Server) queue(it store.Item, text, kind string) error {
	nonce := randomNonce()
	// A re-filed item keeps its first id; say which id this agent was told.
	if a := s.st.LatestAlias(it.ID, it.SessionID); a != "" {
		text = "(this is the item you filed as " + a + ") " + text
	}
	return s.add(store.Delivery{ID: ulid.New(time.Now()), ItemID: it.ID, Machine: it.Machine, SessionID: it.SessionID, Nonce: nonce,
		Text: fmt.Sprintf("[docket %s #%s] %s", it.ID, nonce, text), Kind: kind})
}

// add stores a delivery and kicks the deliverer. One carrying a decision Undo
// can take back (Store.UndoIf withdraws these kinds while they're pending) is
// held for s.hold first, and the deliverer is kicked again when that ends.
func (s *Server) add(d store.Delivery) error {
	switch d.Kind {
	case "answer", "done", "noise":
		if s.hold > 0 {
			d.HoldUntil = time.Now().Add(s.hold).UnixMilli()
		}
	}
	if err := s.st.AddDelivery(d); err != nil {
		return err
	}
	if d.HoldUntil > 0 {
		time.AfterFunc(time.Until(time.UnixMilli(d.HoldUntil)), s.kickDeliver)
		return nil
	}
	s.kickDeliver()
	return nil
}

func randomNonce() string {
	const alphabet = "0123456789abcdefghijkmnpqrstvwxyz"
	b := make([]byte, 8)
	rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

// deliverAll sends pending deliveries (once any hold for an undo is over) and
// retries unconfirmed ones.
//
// Each machine's deliveries go out in turn on their own goroutine, so a
// machine that is down or slow (every call can take minutes) holds up only
// its own; a pass waits a little for them, then leaves a slow machine to
// finish in the background (it's skipped until it has).
func (s *Server) deliverAll(ctx context.Context) {
	pending, err := s.st.DueDeliveries()
	if err != nil {
		s.log.Printf("deliver: %v", err)
		return
	}
	type job struct {
		d     store.Delivery
		retry bool
	}
	work := map[string][]job{}
	for _, d := range pending {
		work[d.Machine] = append(work[d.Machine], job{d, false})
	}
	sent, _ := s.st.Deliveries("sent")
	for _, d := range sent {
		if time.Since(time.Unix(d.SentAt, 0)) > unconfirmedAfter && d.Attempts < 4 {
			// A session without docket's hooks never confirms anything: a
			// retry would only resume it, or type into it, again.
			if sess, _, _ := s.st.GetSession(d.SessionID); !sess.HasPlugin {
				continue
			}
			work[d.Machine] = append(work[d.Machine], job{d, true})
		}
	}
	done := make(chan struct{}, len(work))
	started := 0
	for machine, jobs := range work {
		s.deliverMu.Lock()
		busy := s.delivering[machine]
		if !busy {
			s.delivering[machine] = true
		}
		s.deliverMu.Unlock()
		if busy {
			continue // an earlier pass is still at it
		}
		started++
		go func() {
			defer func() {
				if r := recover(); r != nil {
					s.log.Printf("deliver to %s: panic: %v", machine, r)
				}
				s.deliverMu.Lock()
				delete(s.delivering, machine)
				s.deliverMu.Unlock()
				done <- struct{}{}
			}()
			for _, j := range jobs {
				if ctx.Err() != nil {
					return
				}
				s.deliverOne(ctx, j.d, j.retry)
			}
		}()
	}
	wait := time.After(deliverWait)
	for ; started > 0; started-- {
		select {
		case <-done:
		case <-wait:
			return
		case <-ctx.Done():
			return
		}
	}
}

// deliverWait is how long a delivery pass waits for a slow machine.
const deliverWait = 20 * time.Second

// An agent's message or a notice is given up after this many failed tries
// over at least messageGiveUp (an answer is tried until it lands), so a
// machine that's gone doesn't keep a pile of them retrying.
const (
	maxMessageAttempts = 6
	messageGiveUp      = time.Hour
)

func (s *Server) deliverOne(ctx context.Context, d store.Delivery, retry bool) {
	// The pass read it a while ago (a slow machine may have gone first): an
	// undo or a close may have withdrawn it since.
	if !retry && s.st.DeliveryStatus(d.ID) != "pending" {
		return
	}
	m, ok := s.cfg.Machine(d.Machine)
	if !ok {
		if d.LiveOnly {
			s.st.DeliveryDropped(d.ID, "machine "+d.Machine+" isn't in the config")
			return
		}
		s.st.DeliveryFailed(d.ID, "machine "+d.Machine+" isn't in the config", true)
		return
	}
	sess, _, _ := s.st.GetSession(d.SessionID)
	stop := d.Kind == "done" && strings.Contains(d.Text, handedBack)
	if stop && retry {
		// Only for the close that stands: not one undone since (the
		// hand-off stood again, or the agent closed it after).
		it, _, _ := s.st.GetItem(d.ItemID)
		c := s.st.ClosingDecisionOf(d.ItemID)
		// (A stash closes only an item that was open; the agent closing it
		// after the human makes a stop pointless too.)
		closes := c.Action == "done" || c.Action == "dismiss" || c.Action == "noise" || c.Action == "unstash" ||
			(c.Action == "stash" && (c.Prev == "open" || c.Prev == "snoozed" || c.Prev == "maybe"))
		undone := !closedStatus(it.Status) || !closes || store.AgentClosedToo(it, c)
		if ds, _ := s.st.ItemDeliveries(d.ItemID); !undone {
			for _, x := range ds { // ids are in the order made
				undone = undone || (x.Kind == "note" && x.ID > d.ID && strings.Contains(x.Text, tookBack))
			}
		}
		if undone {
			s.st.DeliveryDropped(d.ID, "the close it reports was undone")
			return
		}
	}
	if stop && sess.State == "ended" && m.Mode != "push" {
		// A stop for a session that has ended: resuming it to say so would
		// waste a turn. If the hand-off still waits unread in its mailbox,
		// the stop waits beside it; if not, nothing is working on the task.
		if !s.handOffUnread(d.ItemID) {
			s.st.DeliveryDropped(d.ID, "the session ended before it went out")
			return
		}
		s.mailbox(ctx, m, d)
		return
	}
	if retry && d.Kind == "answer" {
		// An answer to an item closed since it went out: sending it again
		// would only restart work that's over (a hand-off Cole did himself).
		if it, ok, _ := s.st.GetItem(d.ItemID); ok && closedStatus(it.Status) {
			return
		}
	}
	// Another agent's message is for a running session: docket never resumes
	// one for it.
	if d.Kind == messageKind && (sess.ID == "" || sess.State == "ended") {
		s.messageUndeliverable(d, "that session has ended")
		return
	}
	if why := s.movedOn(sess); why != "" {
		s.dropDelivery(d, why)
		return
	}
	if giveUp := d.Attempts >= maxMessageAttempts && time.Since(time.Unix(d.CreatedAt, 0)) > messageGiveUp; giveUp && d.Kind == messageKind {
		s.messageUndeliverable(d, "docket couldn't reach that session for an hour ("+clipRunes(d.Error, 200)+")")
		return
	} else if giveUp && (d.Kind == "note" || d.Kind == limitKind) {
		s.st.DeliveryDropped(d.ID, "gave up: "+clipRunes(d.Error, 200))
		return
	}
	if d.Kind == limitKind {
		if why := staleNudge(sess, d); why != "" {
			s.st.DeliveryDropped(d.ID, why)
			return
		}
	}
	if m.Mode == "push" {
		return // handed out on the machine's next `docket sync`
	}
	if d.LiveOnly {
		// For a running session's mailbox or nobody: never typed into tmux,
		// never resuming an ended session.
		if sess.State == "ended" || sess.ID == "" || !sess.HasPlugin {
			s.st.DeliveryDropped(d.ID, "the session isn't running")
			return
		}
		s.mailbox(ctx, m, d)
		return
	}
	switch {
	case sess.State == "ended":
		s.resume(ctx, m, sess, d)
	case (!sess.HasPlugin || retry) && sess.Tmux != "":
		// No docket hooks in this session (it started before the plugin was
		// installed), or the hook path didn't confirm: type it into tmux.
		s.paste(ctx, m, sess, d)
	default:
		s.mailbox(ctx, m, d) // idempotent: a resend never delivers twice
	}
}

func (s *Server) mailbox(ctx context.Context, m Machine, d store.Delivery) {
	if m.Mode == "push" {
		return // handed out on the machine's next `docket sync`
	}
	if !s.st.DeliveryTrying(d.ID) {
		return // withdrawn, or it got there
	}
	if mailboxTrying != nil {
		mailboxTrying()
	}
	body, _ := json.Marshal(mailbox.Delivery{ID: d.ID, ItemID: d.ItemID, SessionID: d.SessionID, Nonce: d.Nonce, Text: d.Text, Quiet: d.Quiet})
	if _, err := s.remote(ctx, m, strings.NewReader(string(body)), "mailbox", "put"); err != nil {
		s.st.DeliveryFailed(d.ID, err.Error(), refused(m, err))
		return
	}
	s.markSent(d, "mailbox")
}

func (s *Server) paste(ctx context.Context, m Machine, sess store.Session, d store.Delivery) {
	if !s.st.DeliveryTrying(d.ID) {
		return
	}
	if _, err := s.remote(ctx, m, strings.NewReader(d.Text), "session", "send", "--pane", sess.Tmux); err != nil {
		// Unsafe right now (someone attached, text in the input line, a
		// dialog open): leave it and try again on the next pass.
		s.st.DeliveryFailed(d.ID, err.Error(), false)
		return
	}
	s.markSent(d, "tmux")
}

// resume restarts a finished session in tmux with the answer as its prompt.
// resumeName is the tmux name an ended session is resumed under, and the
// idea (or helper) it keeps: one docket started keeps what it's for, and the
// name docket stops it by.
func (s *Server) resumeName(sess store.Session) (name, idea string) {
	run := sess.Idea
	if strings.HasPrefix(sess.Run, sess.Idea+"-") { // (its id changes: /clear gives it a new one)
		run = sess.Run
	}
	if store.IsHelper(sess.Idea) {
		if h, ok, _ := s.st.GetHelper(sess.Idea); ok && h.SessionID == sess.ID && h.Run != "" {
			run = h.Run
		}
		return run, sess.Idea
	}
	if sess.Idea != "" {
		if i, ok, _ := s.st.GetIdea(sess.Idea); ok && i.SessionID == sess.ID && i.SessionName != "" {
			run = i.SessionName
		}
		return run, sess.Idea
	}
	if sess.Name != "" {
		return sess.Name, ""
	}
	return "docket-" + short(sess.ID), ""
}

// refused reports that a machine answered, and said it can't do it.
func refused(m Machine, err error) bool {
	var r *remoteError
	return m.Mode == "local" || errors.As(err, &r) && r.refused
}

// dropDelivery gives up on a delivery, telling the agent that sent it if it
// was another agent's message.
func (s *Server) dropDelivery(d store.Delivery, why string) {
	if d.Kind == messageKind {
		s.messageUndeliverable(d, why)
		return
	}
	s.st.DeliveryDropped(d.ID, why)
}

// movedOn says why a session docket started gets nothing more (it might
// otherwise be resumed for it), or "": a helper that has another session
// now, or work an email led to that the human called off.
func (s *Server) movedOn(sess store.Session) string {
	if sess.Idea == "" {
		return ""
	}
	if !store.IsHelper(sess.Idea) {
		if s.st.CalledOff(sess) {
			return "that work was called off"
		}
		return ""
	}
	h, ok, err := s.st.GetHelper(sess.Idea)
	if err != nil || ok && (h.SessionID == sess.ID || h.Run != "" && h.Run == sess.Run) {
		return ""
	}
	was := s.st.RunsOfSession(sess.ID)
	if run, ok := s.st.GetRun(sess.Run); ok {
		was = append(was, run)
	}
	for _, run := range was {
		if run.HelperID == sess.Idea {
			return "docket has moved on from that session"
		}
	}
	return ""
}

// leftEnded reports that docket won't resume a session once it has ended:
// [resume] is off, so the human reopens it. One docket started itself, for an
// idea or a question, isn't theirs to reopen, so docket still resumes it.
func (s *Server) leftEnded(sess store.Session) bool {
	return s.cfg.Resume.off() && sess.Idea == ""

}

// neverWoken reports an ended session docket never starts for an answer:
// OpenCode's, which would run under OpenCode's own permissions, not
// [resume]'s. Its answers wait quietly in OpenCode for its next run.
func neverWoken(sess store.Session) bool {
	return sess.State == "ended" && sess.Agent != "" && sess.Agent != "codex"
}

func (s *Server) resume(ctx context.Context, m Machine, sess store.Session, d store.Delivery) {
	if neverWoken(sess) {
		d.Quiet = true
		s.mailbox(ctx, m, d)
		return
	}
	if sess.Kind != "" && sess.Kind != "interactive" && sess.Kind != "bg" {
		s.st.DeliveryFailed(d.ID, "the session has ended and isn't resumable ("+sess.Kind+")", true)
		return
	}
	if sess.Cwd == "" {
		s.st.DeliveryFailed(d.ID, "the session has ended and its folder is unknown", true)
		return
	}
	if s.leftEnded(sess) {
		// The human reopens it: its SessionStart hook then finds the answer.
		if sess.HasPlugin {
			s.mailbox(ctx, m, d)
		} else {
			s.st.DeliveryFailed(d.ID, "the session has ended, and resuming is off ([resume] in docket.toml)", true)
		}
		return
	}
	name, idea := s.resumeName(sess)
	args := []string{"session", "resume", "--id", d.SessionID, "--cwd", sess.Cwd, "--name", name}
	if sess.Agent == "codex" {
		args = append(args, "--agent", "codex")
	}
	if pm := s.cfg.Resume.PermissionMode; pm != "auto" { // an older docket there doesn't know the flag
		args = append(args, "--permission-mode", pm)
	}
	if idea != "" { // one docket started keeps the model and flags it started with
		args = append(append(args, "--idea", idea, "--"), s.ideaClaudeArgs()...)
	}
	if store.IsHelper(idea) && !s.st.RaiseRun(name) { // (or never started it)
		s.st.DeliveryDropped(d.ID, "docket has moved on from that session")
		return
	}
	if !s.st.DeliveryTrying(d.ID) {
		if store.IsHelper(idea) {
			s.st.RaiseOver(name)
		}
		return
	}
	_, err := s.remote(ctx, m, strings.NewReader(d.Text), args...)
	if store.IsHelper(idea) && (err == nil || neverStarted(m, err)) {
		s.st.RaiseOver(name)
	}
	if err != nil && !(store.IsHelper(idea) && d.Attempts > d.Refused && refused(m, err) && strings.Contains(err.Error(), "is already running")) {
		s.st.DeliveryFailed(d.ID, err.Error(), refused(m, err))
		return
	}
	// (A helper's run that's already up, after a try whose result got lost,
	// not one its machine refused: that one worked.)
	s.markSent(d, "resume")
	s.st.PatchSession(d.SessionID, store.SessionPatch{State: store.Str("busy")})
}

package server

import (
	"fmt"
	"strings"
	"time"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/store"
	"github.com/blobspire/docket/internal/ulid"
	"github.com/blobspire/docket/internal/usage"
)

// A Claude usage limit stops a session mid-work. Claude Code queues its own
// "the limit has reset, continue" for some sessions and not for others, so
// work can sit for hours after the reset with nobody there to say go on.
// Once the limit has reset (and Claude Code has had a few minutes to carry
// on by itself), docket tells a session that is still stopped to continue,
// through the same paths that deliver answers. Only a session that can't be
// got going becomes an item.

// limitKind is the delivery kind of docket's "carry on" to a session.
const limitKind = "limit"

const (
	// Without the reset time, docket tries this long after the limit hit,
	// and as long after a nudge the limit stopped again with no newer reset
	// (or one docket couldn't deliver), so such a limit can't make a loop.
	limitRetry = time.Hour
	// The least time between two nudges to one session, whatever its
	// records say: a usage limit's windows are hours long.
	limitGap = 30 * time.Minute
	// A nudge handed to the session's machine that hasn't reached the
	// session in this long didn't get through.
	limitLands = 30 * time.Minute
	// After this many nudges that got it nowhere (each stopped again by a
	// limit with no newer reset, or never delivered), docket stops and tells
	// the human. A stop with a newer reset means the session worked in
	// between: ingest starts the count again.
	maxLimitNudges = 3
)

// limitView is a session a usage limit stopped, and what docket does next.
type limitView struct {
	Session  store.Session
	Limit    string // "5-hour", "weekly", or "" if unknown
	ResetsAt int64  // 0 if unknown
	NudgeAt  int64  // when docket nudges it next (0: no nudge to come)
	Status   string // what's happening, for the Health page

	nudge bool   // due for a nudge now
	stuck string // why it needs the human ("" if it doesn't)
}

// limitStatus decides what to do about one stopped session at now.
func (s *Server) limitStatus(x store.Session, now time.Time) limitView {
	v := limitView{Session: x, Limit: usage.LimitName(x.LimitKind), ResetsAt: x.LimitResetsAt}
	loc := s.cfg.loc
	if loc == nil {
		loc = time.Local
	}
	hm := func(t int64) string { return time.Unix(t, 0).In(loc).Format("Mon 15:04") }
	due := time.Unix(x.LimitHitAt, 0).Add(limitRetry)
	if x.LimitResetsAt > 0 {
		due = time.Unix(x.LimitResetsAt, 0).Add(s.cfg.Limits.after())
	}
	if x.LimitNudgedAt > 0 {
		gap := limitGap
		if x.LimitResetsAt <= x.LimitNudgedAt {
			gap = limitRetry // stopped again with no newer reset
		}
		if next := time.Unix(x.LimitNudgedAt, 0).Add(gap); next.After(due) {
			due = next
		}
	}
	if s.cfg.Limits.off() {
		v.Status = "Stopped. docket doesn't nudge sessions to carry on ([limits] continue = false)."
		return v
	}
	// Work you called off, or a session docket started to answer you that it
	// has since moved on from, isn't to carry on.
	if why := s.movedOn(x); why != "" {
		v.Status = "Stopped. docket doesn't nudge it: " + why + "."
		return v
	}
	// Nor is a new agent's that has answered everything it was asked: a
	// question it's asked later goes to it, and that carries it on.
	if h, ok, _ := s.st.GetHelper(x.Idea); ok && store.IsHelper(x.Idea) && len(s.openQuestions(h)) == 0 {
		v.Status = "Stopped. docket doesn't nudge it: it has answered everything it was asked."
		return v
	}
	if x.Agent != "" {
		v.Status = "Stopped. docket nudges only Claude Code sessions to carry on."
		return v
	}
	tooMany := func() bool {
		if x.LimitNudges < maxLimitNudges {
			return false
		}
		v.Status = fmt.Sprintf("Stopped. docket has nudged it %d times without it getting any work done, and has stopped.", x.LimitNudges)
		v.stuck = fmt.Sprintf("docket nudged it %d times; each time a usage limit stopped it again, or the nudge didn't reach it.", x.LimitNudges)
		return true
	}
	schedule := func(why string) {
		v.NudgeAt = due.Unix()
		v.nudge = !now.Before(due)
		v.Status = why + " docket nudges it " + hm(v.NudgeAt) + " if it hasn't carried on."
	}
	// The newest nudge for this stop. (An earlier stop's doesn't count: the
	// session took it, or carried on, and was stopped again.)
	d, nudged := s.st.LatestNudge(x.ID, x.LimitHitAt)
	if !nudged {
		if tooMany() {
			return v
		}
		switch {
		case x.LimitResetsAt == 0:
			schedule("Stopped; docket doesn't know when the limit resets.")
		case now.Unix() < x.LimitResetsAt:
			schedule("Waiting for the reset.")
		default:
			schedule("The limit has reset.")
		}
		// A busy session is working (Claude Code says so), so the limit has
		// lifted: give its turn up to an hour to finish before nudging.
		if x.State == "busy" && now.Before(due.Add(limitRetry)) {
			v.nudge = false
			v.NudgeAt = due.Add(limitRetry).Unix()
			v.Status = "It's busy, so it may have carried on; docket nudges it " + hm(v.NudgeAt) + " if not."
		}
		return v
	}
	switch d.Status {
	case "confirmed":
		v.Status = "Nudged " + hm(d.CreatedAt) + "; it got the nudge " + hm(d.ConfirmedAt) + "."
		// It got the nudge but hasn't started a turn: nudge again, unless
		// it's busy (a long turn finishes only at its end).
		if x.State != "busy" && now.Sub(time.Unix(d.ConfirmedAt, 0)) >= limitRetry && !tooMany() {
			schedule("It got a nudge but hasn't carried on.")
		}
	case "dropped":
		// Gone for good only if docket keeps failing: a machine that was
		// down for an hour gets another try.
		if !tooMany() {
			schedule("docket couldn't deliver its nudge (" + d.Error + ").")
		}
	default: // pending or sent
		v.Status = "Nudged " + hm(d.CreatedAt) + "; it hasn't reached the session yet."
		if d.Error != "" {
			v.Status += " Last try: " + d.Error
		}
		// Handed to the machine but not taken: no waiting hook and no
		// tmux pane to type it into. (One never handed over is waiting for
		// a laptop to wake, which is no reason to alert anyone.)
		if d.SentAt > 0 && now.Sub(time.Unix(d.SentAt, 0)) >= limitLands {
			v.stuck = "docket's nudge reached " + x.Machine + " " + hm(d.SentAt) + " but not the session: docket's hook isn't waiting in it, and it has no tmux pane to type into."
		}
	}
	return v
}

// watchLimits nudges the sessions a usage limit stopped once it has reset,
// and files an item for one that can't be got going.
func (s *Server) watchLimits(now time.Time) {
	stopped, err := s.st.LimitedSessions()
	if err != nil {
		s.log.Printf("limits: %v", err)
		return
	}
	stuck := map[string]bool{}
	for _, x := range stopped {
		v := s.limitStatus(x, now)
		if v.nudge {
			if s.st.HasUnprocessed(x.ID) {
				continue // its records may say it carried on, or was resumed
			}
			if err := s.nudgeLimited(x, v, now); err != nil {
				s.log.Printf("limits: nudge %s: %v", short(x.ID), err)
			}
			continue
		}
		if v.stuck == "" {
			continue
		}
		key := "limit:" + x.ID
		stuck[key] = true
		what := "Its usage limit"
		if v.Limit != "" {
			what = "Its " + v.Limit + " usage limit"
		}
		body := fmt.Sprintf("%s stopped it %s", what, time.Unix(x.LimitHitAt, 0).In(now.Location()).Format("Mon 15:04"))
		switch r := x.LimitResetsAt; {
		case r > now.Unix():
			body += "; it resets " + time.Unix(r, 0).In(now.Location()).Format("Mon 15:04")
		case r > 0:
			body += " and reset " + time.Unix(r, 0).In(now.Location()).Format("Mon 15:04")
		}
		body += ". " + v.stuck + " Open the session and tell it to continue."
		s.watch(store.Item{ID: ulid.ItemID(), Ongoing: true, Kind: "health", Source: ingest.SrcWatchdog, DedupeKey: key,
			Machine: x.Machine, SessionID: x.ID, Cwd: x.Cwd, Lead: s.leadOf(store.Item{}, x), CreatedAt: now.Unix(),
			Project: firstNonEmptyStr(s.sessionProject(x, map[string][]store.ProjectDir{}), s.cfg.SystemProject), Urgency: "soon",
			Title: fmt.Sprintf("%s on %s is still stopped after its usage limit reset", sessionLabel(x), x.Machine),
			Body:  body})
	}
	// A session that carried on, or ended, needs nobody now.
	if open, err := s.st.Items("open", "snoozed"); err == nil {
		for _, it := range open {
			if strings.HasPrefix(it.DedupeKey, "limit:") && !stuck[it.DedupeKey] {
				s.resolveKey(it.DedupeKey, "the session carried on, or ended")
			}
		}
	}
}

// nudgeLimited tells a session the limit that stopped it has reset.
func (s *Server) nudgeLimited(x store.Session, v limitView, now time.Time) error {
	what := "a Claude usage limit"
	if v.Limit != "" {
		what = "your Claude " + v.Limit + " usage limit"
	}
	loc := now.Location()
	msg := fmt.Sprintf("Your last turn stopped at %s (%s).", what, time.Unix(x.LimitHitAt, 0).In(loc).Format("Mon 15:04"))
	if x.LimitResetsAt > 0 {
		msg += fmt.Sprintf(" It reset at %s, so continue from where you left off.", time.Unix(x.LimitResetsAt, 0).In(loc).Format("15:04"))
	} else {
		msg += " It has probably reset by now, so continue from where you left off; if it stops you again, docket tries again later."
	}
	msg += fmt.Sprintf(" This is docket's automatic notice, not a new request from %s.", s.cfg.Person)
	nonce := randomNonce()
	if err := s.st.PatchSession(x.ID, store.SessionPatch{LimitNudges: store.Int(x.LimitNudges + 1), LimitNudgedAt: store.Int(now.Unix())}); err != nil {
		return err
	}
	return s.add(store.Delivery{ID: ulid.New(now), Machine: x.Machine, SessionID: x.ID, Nonce: nonce,
		Text: fmt.Sprintf("[docket #%s] %s", nonce, msg), Kind: limitKind, LimitHitAt: x.LimitHitAt})
}

// staleNudge says why a nudge to carry on must not go out now ("" if it
// may): it's for a running session a usage limit stopped. An ended one was
// ended on purpose, and isn't resumed for it; one that carried on since
// docket made it needs no nudge, and one stopped again gets its own.
func staleNudge(sess store.Session, d store.Delivery) string {
	switch {
	case sess.ID == "" || sess.State == "ended":
		return "the session has ended"
	case sess.LimitHitAt == 0:
		return "the session carried on by itself"
	case d.LimitHitAt != sess.LimitHitAt:
		return "it was for an earlier stop: the session carried on, and a usage limit stopped it again"
	case d.CreatedAt < sess.StartedAt:
		return "the session was resumed since: docket gives whoever resumed it time to type first"
	}
	return ""
}

// LimitedSessions lists the running sessions a usage limit stopped, for the
// Health page.
func (s *Server) LimitedSessions() []limitView {
	stopped, _ := s.st.LimitedSessions()
	now := s.cfg.Now()
	out := make([]limitView, 0, len(stopped))
	for _, x := range stopped {
		out = append(out, s.limitStatus(x, now))
	}
	return out
}

// sessionLabel names a session for a person: its name, else its folder and id.
func sessionLabel(x store.Session) string {
	if n := cleanLine(x.Name, 80); n != "" {
		return "Session “" + n + "”"
	}
	if p := project(x.Cwd); p != "" {
		return "A " + cleanLine(p, 60) + " session (" + short(x.ID) + ")"
	}
	return "Session " + short(x.ID)
}

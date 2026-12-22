package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/store"
	"github.com/blobspire/docket/internal/ulid"
)

// Claude Code asks once per folder whether to trust it. A session docket
// starts in a folder Claude hasn't trusted waits on that question, detached,
// and never reports in. docket doesn't answer it on its own: it notices within
// a minute, tells the human which folder, and answers yes only when they tap
// Trust the folder. Claude remembers the answer for that folder.

const (
	blockedTrust    = "trust"
	trustCheckAfter = 45 * time.Second // a start this old that hasn't reported in: look at its screen
)

var errUnchanged = errors.New("unchanged")

// peekRun asks a machine docket reaches what an idea session's pane shows.
func (s *Server) peekRun(ctx context.Context, m Machine, name string) (sessions.Peek, error) {
	if s.peekFn != nil {
		return s.peekFn(ctx, m, name)
	}
	if s.startFn != nil {
		return sessions.Peek{}, errors.New("tests replace starts and never look at real panes")
	}
	out, err := s.remote(ctx, m, nil, "session", "peek", "--name", name)
	if err != nil {
		return sessions.Peek{}, err // an older docket there doesn't know peek
	}
	var p sessions.Peek
	err = json.Unmarshal(out, &p)
	return p, err
}

// trustRun answers Claude's trust question on a machine docket reaches.
func (s *Server) trustRun(ctx context.Context, m Machine, name, dir string) error {
	if s.trustFn != nil {
		return s.trustFn(ctx, m, name, dir)
	}
	if s.startFn != nil {
		return errors.New("tests replace starts and never answer real panes")
	}
	_, err := s.remote(ctx, m, nil, "session", "trust", "--name", name, "--cwd", dir)
	return err
}

// checkTrust looks at the screen of a start that hasn't reported in yet, on a
// machine docket reaches, and reports whether it waits on the trust question.
func (s *Server) checkTrust(ctx context.Context, m Machine, i store.Idea) bool {
	p, err := s.peekRun(ctx, m, i.SessionName)
	if err != nil || p.State != blockedTrust {
		return false
	}
	s.markTrustBlocked(ctx, i, firstNonEmptyStr(p.Dir, i.Dir))
	return true
}

func trustError(machine, dir string) string {
	return fmt.Sprintf("Claude on %s is asking whether to trust %s before it can start. Tap Trust the folder to say yes; Claude asks once per folder.", machine, dir)
}

// markTrustBlocked records that an idea's current run waits on the trust
// question. A start that turns out blocked buzzes the phone, once per idea
// and folder: the idea goes nowhere until the human answers.
func (s *Server) markTrustBlocked(ctx context.Context, i store.Idea, dir string) {
	was := i.Status
	got, err := s.st.EditIdea(i.ID, func(x *store.Idea) error {
		if x.SessionID != "" || x.SessionName != i.SessionName || (x.Status != store.IdeaStarting && x.Status != store.IdeaFailed) {
			return errUnchanged
		}
		if x.Status == store.IdeaFailed && x.Blocked == blockedTrust {
			return errUnchanged
		}
		was = x.Status
		x.Status, x.Blocked, x.Error = store.IdeaFailed, blockedTrust, trustError(x.Machine, dir)
		return nil
	})
	if err != nil {
		return
	}
	s.log.Printf("idea %s: %s waits for %s to be trusted on %s", got.ID, got.SessionName, dir, got.Machine)
	if was != store.IdeaStarting {
		return // it had already failed: the human is looking at it, or knows
	}
	key := "idea:trust-pushed:" + got.ID + ":" + dir
	if s.st.Get(key) != "" {
		return
	}
	s.st.Set(key, time.Now().Format(time.RFC3339))
	click := ""
	if s.cfg.PublicURL != "" {
		click = strings.TrimRight(s.cfg.PublicURL, "/") + "/ideas#" + got.ID
	}
	body := fmt.Sprintf("Claude on %s needs you to trust %s before it can start %q. Tap Trust the folder on the Ideas page.", got.Machine, dir, got.Title)
	if err := s.push(ctx, "An idea is waiting on you", body, click, prioHigh, "lock"); err != nil && !errors.Is(err, errSentLate) {
		s.log.Printf("idea %s: push: %v", got.ID, err)
	}
}

// ApplyTrustBlocked records the idea sessions a push machine reported waiting
// on the trust question (tmux session name → folder).
func (s *Server) ApplyTrustBlocked(machine string, blocked map[string]string) {
	if len(blocked) == 0 {
		return
	}
	// New agents' runs too.
	if hs, err := s.st.Helpers(store.HelpStarting); err == nil {
		for _, h := range hs {
			dir, ok := blocked[h.Run]
			if !ok || h.Run == "" || h.Machine != machine || h.SessionID != "" || s.helpTrustPending(h) {
				continue
			}
			s.markHelperTrust(context.Background(), h, firstNonEmptyStr(dir, h.Dir))
		}
	}
	ideas, err := s.st.Ideas(store.IdeaStarting, store.IdeaFailed)
	if err != nil {
		return
	}
	for _, i := range ideas {
		dir, ok := blocked[i.SessionName]
		if !ok || i.SessionName == "" || i.Machine != machine || i.SessionID != "" || s.trustPending(i) {
			continue
		}
		s.markTrustBlocked(context.Background(), i, firstNonEmptyStr(dir, i.Dir))
	}
}

// trustPending reports whether the human's Trust the folder is on its way to
// a push machine: what that machine reports meanwhile is from before it.
func (s *Server) trustPending(i store.Idea) bool {
	starts, _ := s.st.StartsForIdea(i.ID)
	for _, st := range starts {
		if st.Op != "trust" || st.Name != i.SessionName {
			continue
		}
		if st.Status == "pending" || (st.Status == "sent" && time.Since(time.Unix(st.SentAt, 0)) < 90*time.Second) {
			return true
		}
	}
	return false
}

// trustStillWanted reports whether a laptop should still answer the trust
// question the human tapped for: the idea (or new agent) still waits on that
// run.
func (s *Server) trustStillWanted(st store.Start) bool {
	if store.IsHelper(st.IdeaID) { // a new agent's run, after Try again
		h, ok, _ := s.st.GetHelper(st.IdeaID)
		return ok && h.Run == st.Name && h.SessionID == "" && h.Status == store.HelpStarting
	}
	i, ok, _ := s.st.GetIdea(st.IdeaID)
	return ok && i.SessionName == st.Name && i.SessionID == "" &&
		(i.Status == store.IdeaStarting || (i.Status == store.IdeaFailed && i.Blocked == blockedTrust))
}

// startStillWanted reports whether a laptop should still run a start: its
// idea (or the new agent docket started to answer a question) still waits
// on that run.
func (s *Server) startStillWanted(st store.Start) bool {
	if store.IsHelper(st.IdeaID) {
		h, ok, _ := s.st.GetHelper(st.IdeaID)
		return ok && h.Run == st.Name && h.SessionID == "" && h.Status == store.HelpStarting
	}
	i, ok, _ := s.st.GetIdea(st.IdeaID)
	return ok && i.SessionName == st.Name && i.SessionID == "" && i.Status == store.IdeaStarting
}

// trustIdea answers the trust question for the human, who tapped Trust the
// folder, and lets the start go on.
func (s *Server) trustIdea(ctx context.Context, i store.Idea) error {
	if i.Status != store.IdeaFailed || i.Blocked != blockedTrust || i.SessionName == "" {
		return errors.New("it isn't waiting for a folder to be trusted")
	}
	m, ok := s.cfg.Machine(i.Machine)
	if !ok {
		return fmt.Errorf("machine %s isn't in the config any more; Try again", i.Machine)
	}
	// Claimed first: a second tap (another page) finds it starting.
	if _, err := s.st.EditIdea(i.ID, func(x *store.Idea) error {
		if x.Status != store.IdeaFailed || x.Blocked != blockedTrust || x.SessionName != i.SessionName {
			return errors.New("it isn't waiting for a folder to be trusted")
		}
		x.Status, x.Error, x.StartedAt = store.IdeaStarting, "", time.Now().Unix()
		return nil
	}); err != nil {
		return err
	}
	var err error
	if m.Mode == "push" {
		err = s.st.AddStart(store.Start{ID: ulid.Fresh(time.Now()), Machine: m.Name, Op: "trust", Name: i.SessionName, Cwd: i.Dir, IdeaID: i.ID})
	} else if err = s.trustRun(ctx, m, i.SessionName, i.Dir); err != nil {
		err = fmt.Errorf("couldn't answer it on %s: %v", m.Name, err)
	}
	if err != nil {
		s.st.EditIdea(i.ID, func(x *store.Idea) error {
			if x.Status == store.IdeaStarting && x.SessionID == "" && x.SessionName == i.SessionName {
				x.Status, x.Blocked = store.IdeaFailed, blockedTrust
				x.Error = "Couldn't answer Claude's trust question: " + err.Error()
				if sessions.Gone(err.Error()) {
					x.Blocked = "" // nothing left to answer: Try again
				}
			}
			return nil
		})
		return err
	}
	s.kickIdeas()
	return nil
}

// recheckFailedStart looks at the screen of a start that failed because it
// never reported in (before docket looked for the question), on a machine
// docket reaches, so a session already waiting on the trust question gets
// its Trust the folder button too. Once it has had a look, it doesn't again.
func (s *Server) recheckFailedStart(ctx context.Context, i store.Idea) {
	if i.SessionID != "" || i.SessionName == "" || i.Blocked != "" || !startTimedOut(i.Error) {
		return
	}
	m, ok := s.cfg.Machine(i.Machine)
	if !ok || m.Mode == "push" {
		return // a push machine reports its blocked sessions with every sync
	}
	key := "idea:peeked:" + i.SessionName
	tries, _ := strconv.Atoi(s.st.Get(key))
	if tries < 0 || tries >= 5 {
		return
	}
	p, err := s.peekRun(ctx, m, i.SessionName)
	if err != nil {
		s.st.Set(key, strconv.Itoa(tries+1)) // unreachable for now: a few more tries
		return
	}
	s.st.Set(key, "-1")
	if p.State == blockedTrust {
		s.markTrustBlocked(ctx, i, firstNonEmptyStr(p.Dir, i.Dir))
	}
}

// startTimedOut reports whether an idea failed because its session never
// reported in (and not for a reason a new look can't change).
func startTimedOut(err string) bool {
	return strings.Contains(err, "didn't report in") || strings.Contains(err, "never reported in") || strings.Contains(err, "no session reported in")
}

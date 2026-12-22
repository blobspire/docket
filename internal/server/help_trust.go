package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/store"
	"github.com/blobspire/docket/internal/ulid"
)

// A new agent's first run in a folder Claude hasn't trusted waits on Claude's
// trust question, as an idea's does (ideas_trust.go). docket notices within a
// minute, and the questions fail saying which folder. Try again on one of
// them answers yes on that same run, which goes on with them: a new run
// there would only be asked again.

// trustingKey marks a helper's run whose trust question docket is answering
// on a machine it reaches.
const trustingKey = "help:trusting:"

func helpTrustError(machine, dir string) string {
	return fmt.Sprintf("Claude on %s is asking whether to trust %s before it can start. Try again to say yes; Claude asks once per folder.", machine, dir)
}

// helperAtTrust looks at the screen of a helper's start that hasn't reported
// in yet, on a machine docket reaches, and reports whether it waits on the
// trust question.
func (s *Server) helperAtTrust(ctx context.Context, m Machine, h store.Helper) bool {
	if s.st.Get(trustingKey+h.Run) != "" {
		return false // your answer is on its way: what the screen shows is from before it
	}
	p, err := s.peekRun(ctx, m, h.Run)
	if err != nil || p.State != blockedTrust {
		return false
	}
	s.markHelperTrust(ctx, h, firstNonEmptyStr(p.Dir, h.Dir))
	return true
}

// markHelperTrust fails a starting helper that waits on the trust question,
// keeping its run for Try again, and buzzes the phone once per helper and
// folder: the human is waiting for an answer that can't come until then.
func (s *Server) markHelperTrust(ctx context.Context, h store.Helper, dir string) {
	if !s.st.FailHelper(h, helpTrustError(h.Machine, dir)) {
		return
	}
	s.st.Set(store.HelpTrustKey+h.Run, dir)
	s.log.Printf("helper %s: %s waits for %s to be trusted on %s", h.ID, h.Run, dir, h.Machine)
	key := "help:trust-pushed:" + h.ID + ":" + dir
	if s.st.Get(key) != "" {
		return
	}
	s.st.Set(key, time.Now().Format(time.RFC3339))
	it, _, _ := s.st.GetItem(h.ItemID)
	body := fmt.Sprintf("Claude on %s needs you to trust %s before it can answer you about %q. Tap Try again on the item to say yes.", h.Machine, dir, it.Title)
	if err := s.push(ctx, "A question is waiting on you", body, s.itemURL(h.ItemID), prioHigh, "lock"); err != nil && !errors.Is(err, errSentLate) {
		s.log.Printf("helper %s: push: %v", h.ID, err)
	}
}

// helpTrustPending reports whether the human's Try again is on its way to a
// laptop as a trust answer: what that machine reports meanwhile is from
// before it.
func (s *Server) helpTrustPending(h store.Helper) bool {
	starts, _ := s.st.StartsForIdea(h.ID)
	for _, st := range starts {
		if st.Op == "trust" && st.Name == h.Run &&
			(st.Status == "pending" || (st.Status == "sent" && time.Since(time.Unix(st.SentAt, 0)) < 90*time.Second)) {
			return true
		}
	}
	return false
}

// trustHelper answers the trust question on a helper's run, for the human
// who tapped Try again, and lets the start go on.
func (s *Server) trustHelper(h store.Helper) error {
	m, ok := s.cfg.Machine(h.Machine)
	if !ok {
		return fmt.Errorf("machine %s isn't in the config any more; ask again", h.Machine)
	}
	if !s.st.ResumeStart(h) { // claimed first: a second tap finds it starting
		return errors.New("it's already being tried again")
	}
	var err error
	if m.Mode == "push" {
		err = s.st.AddStart(store.Start{ID: ulid.Fresh(time.Now()), Machine: m.Name, Op: "trust", Name: h.Run, Cwd: h.Dir, IdeaID: h.ID})
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		s.st.Set(trustingKey+h.Run, "1")
		err = s.trustRun(ctx, m, h.Run, h.Dir)
		s.st.Set(trustingKey+h.Run, "")
		if err != nil {
			err = fmt.Errorf("couldn't answer it on %s: %v", m.Name, err)
		}
	}
	if err != nil {
		s.trustFailed(h.ID, h.Run, err.Error())
		return err
	}
	if m.Mode != "push" {
		// Answered: if it still never reports in, Try again starts afresh.
		s.st.Set(store.HelpTrustKey+h.Run, "")
	}
	s.kickHelpers()
	return nil
}

// trustFailed fails a helper again whose trust answer didn't go through. If
// its session is gone, there's nothing left to answer: Try again starts a
// new one.
func (s *Server) trustFailed(id, run, why string) {
	h, ok, _ := s.st.GetHelper(id)
	if !ok || h.Run != run || h.Status != store.HelpStarting || h.SessionID != "" {
		return
	}
	if sessions.Gone(why) {
		s.st.Set(store.HelpTrustKey+run, "")
	}
	s.failHelper(h, "Couldn't answer Claude's trust question: "+why)
}

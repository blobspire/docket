package ingest

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/store"
)

// ideaRecord applies `docket idea done|save|take`: an agent reporting on an
// idea the human dictated.
func ideaRecord(s *store.Store, r record.Record, sid string) error {
	var p struct {
		Op  string `json:"op"`
		ID  string `json:"id"`
		Why string `json:"why"`
	}
	_ = json.Unmarshal(r.Payload, &p)
	if p.ID == "" {
		return nil
	}
	if _, ok, err := s.GetIdea(p.ID); err != nil || !ok || !mayWorkOn(s, p.ID, sid, r) {
		return err
	}
	why := clip(strings.TrimSpace(p.Why), 4000)
	var item string
	touched := false
	_, err := s.EditIdea(p.ID, func(i *store.Idea) error {
		switch p.Op {
		case "done":
			i.Status = store.IdeaBuilt
		case "save":
			i.Status = store.IdeaSaved
		case "take":
			if sid == "" || store.IdeaRunning(i.Status) || i.Status == store.IdeaProposed {
				return nil // someone is already on it
			}
			i.Status = store.IdeaResearching
			i.SessionID, i.Machine, i.Error = sid, r.Machine, ""
			touched = true
			if i.StartedAt == 0 {
				i.StartedAt = parseTS(r.TS)
			}
			return nil
		default:
			return nil
		}
		if why != "" {
			i.Note = why
		}
		i.Error = ""
		item, touched = i.ItemID, true
		return nil
	})
	if err != nil {
		return err
	}
	if touched {
		s.TouchIdea(p.ID)
	}
	// The proposal is settled: it no longer waits on anyone.
	if item != "" {
		note := "the idea shipped"
		if p.Op == "save" {
			note = "the idea was saved for later"
		}
		return closeItem(s, item, firstNonEmpty(why, note))
	}
	return nil
}

// mayWorkOn reports whether a session can work on an idea, propose a plan
// for it or settle it. One answering questions can't, and nor can one whose
// work on it the human called off.
func mayWorkOn(s *store.Store, ideaID, sid string, r record.Record) bool {
	return helperFrom(s, sid, r) == "" && !s.CalledOff(store.Session{ID: sid, Idea: ideaID, Run: r.Env["DOCKET_RUN"]})
}

// ideaOn reports an idea docket placed on this machine: a shared machine's
// records touch only those.
func ideaOn(s *store.Store, id, machine string) bool {
	i, ok, _ := s.GetIdea(id)
	return ok && i.Machine != "" && i.Machine == machine
}

// linkProposal ties a `docket propose` item to its idea: the idea now waits
// on the human. A newer proposal replaces the old one.
func linkProposal(s *store.Store, r record.Record, ideaID, itemID, sid, machine string) error {
	idea, ok, err := s.GetIdea(ideaID)
	if err != nil || !ok {
		return err
	}
	// It's a plan for the idea whoever filed it, linked or not.
	if idea.FromEmail() {
		if err := s.Set(store.EmailProposal+itemID, "1"); err != nil {
			return err
		}
	}
	if !mayWorkOn(s, ideaID, sid, r) {
		return nil
	}
	old := ""
	_, err = s.EditIdea(ideaID, func(i *store.Idea) error {
		old = i.ItemID
		i.ItemID = itemID
		if i.Status != store.IdeaBuilt {
			i.Status = store.IdeaProposed
		}
		if i.SessionID == "" && sid != "" {
			i.SessionID = sid
			if machine != "" {
				i.Machine = machine
			}
		}
		i.Error = ""
		return nil
	})
	if err != nil {
		return err
	}
	if old != "" && old != itemID {
		if idea.FromEmail() { // it may be from before docket marked them
			if err := s.Set(store.EmailProposal+old, "1"); err != nil {
				return err
			}
		}
		return closeItem(s, old, "replaced by a newer proposal")
	}
	return nil
}

// sessionStarted applies a push machine's report on a session docket asked
// it to start.
func sessionStarted(s *store.Store, r record.Record) error {
	var p struct {
		StartID string `json:"start_id"`
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(r.Payload, &p)
	if p.StartID == "" {
		return nil
	}
	st, changed, err := s.StartResultFrom(r.Machine, p.StartID, p.OK, clip(p.Error, 500))
	if err != nil || !changed || p.OK || st.IdeaID == "" || st.Op != "start" {
		return err
	}
	if store.IsHelper(st.IdeaID) {
		return nil // not an idea: the server sees the failed start and places the helper again
	}
	// It didn't start there: back in the queue, where placement skips this
	// machine for it.
	_, err = s.EditIdea(st.IdeaID, func(i *store.Idea) error {
		if i.Status == store.IdeaStarting && i.SessionID == "" {
			i.Status = store.IdeaQueued
			i.Error = "couldn't start on " + st.Machine + ": " + clip(p.Error, 300)
		}
		return nil
	})
	return err
}

// sessionStopped applies a push machine's report on a session docket asked
// it to stop: a helper's, or a build the human called off. (An idea's other
// sessions aren't tracked.)
func sessionStopped(s *store.Store, r record.Record) error {
	var p struct {
		StartID string `json:"start_id"`
		OK      bool   `json:"ok"`
		Busy    bool   `json:"busy"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(r.Payload, &p)
	if p.StartID == "" {
		return nil
	}
	// (Only from the machine it was meant for: start ids are guessable.)
	st, changed, err := s.StartResultFrom(r.Machine, p.StartID, p.OK || p.Busy, clip(p.Error, 500))
	if err != nil || !changed || st.Op != "stop" {
		return err
	}
	run, _ := s.GetRun(st.Name)
	switch {
	case p.OK:
		s.StopTried(run, store.StopDone)
		if run, ok := s.GetRun(st.Name); ok && run.State == store.RunStopped && run.SessionID != "" {
			return s.PatchSession(run.SessionID, store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Unix())})
		}
	case p.Busy:
		s.StopTried(run, store.StopBusy)
	default:
		s.StopTried(run, store.StopFailed)
	}
	return nil
}

// sessionTrusted applies a push machine's report on answering Claude's
// folder-trust question for the human. If the answer didn't take, the idea
// says why, and Trust the folder is offered again (a new agent's question
// says why, and Try again answers again).
func sessionTrusted(s *store.Store, r record.Record) error {
	var p struct {
		StartID string `json:"start_id"`
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(r.Payload, &p)
	if p.StartID == "" {
		return nil
	}
	st, changed, err := s.StartResultFrom(r.Machine, p.StartID, p.OK, clip(p.Error, 500))
	if err != nil || !changed || st.IdeaID == "" || st.Op != "trust" {
		return err
	}
	if store.IsHelper(st.IdeaID) && p.OK {
		// Answered: if it still never reports in, Try again starts afresh.
		s.Set(store.HelpTrustKey+st.Name, "")
		return nil
	}
	if p.OK {
		return nil
	}
	if store.IsHelper(st.IdeaID) { // a new agent's run: it fails again, saying why
		h, ok, err := s.GetHelper(st.IdeaID)
		if err != nil || !ok || h.Run != st.Name || h.Status != store.HelpStarting || h.SessionID != "" {
			return err
		}
		if sessions.Gone(p.Error) {
			s.Set(store.HelpTrustKey+h.Run, "") // nothing left to answer: Try again starts afresh
		}
		s.FailHelper(h, "Couldn't answer Claude's trust question on "+st.Machine+": "+clip(p.Error, 300))
		return nil
	}
	_, err = s.EditIdea(st.IdeaID, func(i *store.Idea) error {
		if i.SessionName == st.Name && i.SessionID == "" && (i.Status == store.IdeaStarting || i.Status == store.IdeaFailed) {
			i.Status, i.Blocked = store.IdeaFailed, "trust"
			i.Error = "Couldn't answer Claude's trust question on " + st.Machine + ": " + clip(p.Error, 300)
			if sessions.Gone(p.Error) {
				i.Blocked = "" // nothing left to answer: Try again
			}
		}
		return nil
	})
	return err
}

func closeItem(s *store.Store, id, note string) error {
	it, ok, err := s.GetItem(id)
	if err != nil || !ok {
		return err
	}
	if !active(it.Status) && it.Status != "delivered" {
		return nil
	}
	if s.Get(store.ClosedBy+id) != "" { // another agent closed it before; this is its own
		s.Set(store.ClosedBy+id, "")
	}
	return s.SetStatus(id, "done", note, "")
}

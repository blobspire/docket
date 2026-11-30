package ingest

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/blobspire/docket/internal/record"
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
	i, ok, err := s.GetIdea(p.ID)
	if err != nil || !ok || !mayWorkOn(s, p.ID, sid, r) {
		return err
	}
	if i.FromEmail() && p.Op == "take" {
		s.MarkEmailWork(sid)
	}
	why := clip(strings.TrimSpace(p.Why), 4000)
	var item string
	_, err = s.EditIdea(p.ID, func(i *store.Idea) error {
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
		item = i.ItemID
		return nil
	})
	if err != nil {
		return err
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

// linkProposal ties a `docket propose` item to its idea: the idea now waits
// on the human. A newer proposal replaces the old one.
func linkProposal(s *store.Store, r record.Record, ideaID, itemID, sid, machine string) error {
	idea, ok, err := s.GetIdea(ideaID)
	if err != nil || !ok || !mayWorkOn(s, ideaID, sid, r) {
		return err
	}
	if idea.FromEmail() {
		s.MarkEmailWork(sid)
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
	st, changed, err := s.StartResult(p.StartID, p.OK, clip(p.Error, 500))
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
	st, changed, err := s.StartResult(p.StartID, p.OK || p.Busy, clip(p.Error, 500))
	if err != nil || !changed || st.Op != "stop" || st.Machine != r.Machine {
		return err
	}
	switch {
	case p.OK:
		s.StopTried(st.Name, store.StopDone)
		if run, ok := s.GetRun(st.Name); ok && run.State == store.RunStopped && run.SessionID != "" {
			return s.PatchSession(run.SessionID, store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Unix())})
		}
	case p.Busy:
		s.StopTried(st.Name, store.StopBusy)
	default:
		s.StopTried(st.Name, store.StopFailed)
	}
	return nil
}

func closeItem(s *store.Store, id, note string) error {
	it, ok, err := s.GetItem(id)
	if err != nil || !ok {
		return err
	}
	if !active(it.Status) && it.Status != "delivered" {
		return nil
	}
	return s.SetStatus(id, "done", note, "")
}

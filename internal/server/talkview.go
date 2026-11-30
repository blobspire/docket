package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/blobspire/docket/internal/store"
)

// talkView is an item's conversation, as its sheet shows it.
type talkView struct {
	Msgs    []talkMsg
	Asking  bool   // an agent is on a question: the open sheet reloads when that changes
	Unseen  bool   // it has an answer (or a failure) you haven't seen
	Last    string // its last message, which seeing it marks seen
	Session store.Session
	Targets string // who can take a question (askTargets), as JSON
	CanAsk  bool
	Stamp   string // store.ItemStamp, read before what the page shows: the open sheet updates when that changes
}

type talkMsg struct {
	store.Talk
	You    bool
	From   string // who answered
	Status string // where a question is, in a few words
	Retry  bool   // a question that failed and can be tried again
	Plain  bool   // shown as plain text: the agent that wrote it read an email
}

// talkFor builds an item's conversation.
func (s *Server) talkFor(it store.Item, ds []store.Delivery) *talkView {
	v := &talkView{}
	targets := s.askTargets(it)
	if v.CanAsk = len(targets) > 0; v.CanAsk {
		b, _ := json.Marshal(targets)
		v.Targets = string(b)
	}
	talk, _ := s.st.TalkOn(it.ID)
	if len(talk) == 0 {
		return v
	}
	byID := map[string]store.Delivery{}
	for _, d := range ds {
		byID[d.ID] = d
	}
	hs, _ := s.st.HelpersOn(it.ID)
	helpers := map[string]store.Helper{}
	for _, h := range hs {
		helpers[h.ID] = h
	}
	for _, t := range talk {
		m := talkMsg{Talk: t, You: t.Who == "you", Plain: t.Via == store.ViaEmail}
		if m.You {
			m.Status = s.askStage(t, byID[t.DeliveryID], helpers[t.Via])
			m.Retry = t.Status == store.AskFailed && t.Via != store.ViaOwn
			v.Asking = v.Asking || t.Status == store.AskWaiting || t.Status == store.AskSent
			v.Unseen = v.Unseen || t.Status == store.AskFailed && t.SeenAt == 0
		} else {
			m.From = answerFrom(t)
			v.Unseen = v.Unseen || t.SeenAt == 0
		}
		v.Msgs = append(v.Msgs, m)
		v.Last = t.ID
	}
	// The session of the agent the conversation is with, unless it's the
	// item's own, which the sheet links already.
	for _, t := range slices.Backward(talk) {
		if t.Who != "you" {
			continue
		}
		if h, ok := helpers[t.Via]; ok && h.SessionID != "" {
			v.Session, _, _ = s.st.GetSession(h.SessionID)
		}
		break
	}
	return v
}

func answerFrom(t store.Talk) string {
	on := ""
	if t.Machine != "" {
		on = " on " + t.Machine
	}
	switch {
	case t.Via == store.ViaEmail:
		return "The email agent"
	case t.Via == store.ViaOwn:
		return "Its agent" + on
	}
	return "New agent" + on
}

// askStage says where a question is, in a few words.
func (s *Server) askStage(t store.Talk, d store.Delivery, h store.Helper) string {
	switch {
	case t.Status == store.AskAnswered:
		return ""
	case t.Status == store.AskFailed:
		return "not answered: " + firstNonEmptyStr(t.Error, "something went wrong")
	case t.Via == store.ViaOwn:
		sess, _, _ := s.st.GetSession(t.SessionID)
		return askStatus(d, sess.State == "ended")
	case t.Via == store.ViaEmail && t.Status == store.AskWaiting:
		return "waiting for the email agent"
	case t.Via == store.ViaEmail:
		return "the email agent is reading"
	}
	switch h.Status {
	case store.HelpQueued:
		return firstNonEmptyStr(h.Error, "starting an agent")
	case store.HelpAway:
		return firstNonEmptyStr(h.Error, "waiting for a machine")
	case store.HelpStarting:
		return "starting an agent on " + h.Machine
	}
	if t.Status == store.AskWaiting || t.Had == "" {
		if d.Error != "" {
			return "not delivered yet: " + d.Error
		}
		if m, _ := s.cfg.Machine(h.Machine); !s.upNow(m) {
			if m.Mode == "push" {
				return "waiting for " + m.Name + " to wake up"
			}
			return "waiting until docket can reach " + h.Machine
		}
		return "on its way to the agent on " + h.Machine
	}
	sess, _, _ := s.st.GetSession(h.SessionID)
	switch sess.State {
	case "busy":
		return "an agent on " + h.Machine + " is working on it"
	case "waiting":
		return "the agent is waiting for you in its session (" + firstNonEmptyStr(oneLine(sess.WaitingFor, 80), "input") + ")"
	case "ended":
		return "the agent's session ended"
	}
	return "an agent on " + h.Machine + " has it"
}

// talkSeen records that the human saw a conversation, up to the last
// message their screen showed.
func (s *Server) talkSeen(w http.ResponseWriter, r *http.Request) {
	if err := s.st.SeeTalk(r.PathValue("id"), r.FormValue("upto")); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
}

// newAnswer is an answer waiting on an item the docket's lists don't show
// (it's closed, or a progress entry): without its own line it'd be missed.
type newAnswer struct {
	store.Item
	Failed bool
	At     int64
}

// newAnswers lists them, newest first. shown holds the ids the page lists.
func (s *Server) newAnswers(states map[string]store.TalkState, shown map[string]bool) []newAnswer {
	var out []newAnswer
	for id, st := range states {
		if shown[id] || (st.Unseen == 0 && !st.Failed) {
			continue
		}
		it, ok, err := s.st.GetItem(id)
		if err != nil || !ok {
			continue
		}
		out = append(out, newAnswer{Item: it, Failed: st.Unseen == 0, At: st.At})
	}
	slices.SortFunc(out, func(a, b newAnswer) int { return int(b.At - a.At) })
	return out
}

// askStatus says where a question to the agent that filed its item is;
// ended says its session has.
func askStatus(d store.Delivery, ended bool) string {
	switch d.Status {
	case "confirmed":
		return "the agent has it"
	case "sent":
		switch d.Method {
		case "resume":
			return "sent to the agent, resuming its session"
		case "mailbox":
			if ended {
				return "in the agent's mailbox on " + d.Machine + "; its session ended, so it gets this when it's resumed"
			}
		}
		return "sent to the agent"
	case "dropped":
		return "couldn't reach the agent"
	}
	if d.Error != "" {
		return "not delivered yet: " + d.Error
	}
	return "on its way to the agent"
}

var errNoItem = errors.New("the item is gone")

// askDictation turns a dictated question into one on its item.
func (s *Server) askDictation(d store.Dictation) {
	it, ok, err := s.st.ResolveItem(d.AskItem)
	if err == nil && !ok {
		err = errNoItem
	}
	if err == nil {
		voice := d.Source == "voice"
		// Its id comes from the dictation's, so a crash after it's asked
		// doesn't ask it twice.
		id := "ask-" + strings.Repeat("0", 8) + strings.TrimPrefix(d.ID, "dict-")
		err = s.Ask(it, id, d.Text, d.AskTo, voice)
	}
	// What you said was for the agent you picked. If that one can't take it
	// any more, it's only sent to another when you say so.
	gone := errors.Is(err, errAgentGone)
	if gone {
		err = errors.New("the agent you picked can't take it any more (Try again sends it to whoever the item would go to now)")
	}
	s.st.EditDictation(d.ID, func(x *store.Dictation) error {
		if x.Status != store.DictRouting {
			return nil
		}
		x.Status, x.Error = store.DictRouted, ""
		if err != nil {
			x.Status, x.Error = store.DictFailed, "couldn't ask: "+err.Error()
			if gone {
				x.AskTo = ""
			}
		}
		return nil
	})
}

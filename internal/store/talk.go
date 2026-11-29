package store

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Asking an agent about an item. Each item has a conversation: what the human
// asked or wanted done (Who "you") and what agents answered (Who "agent").
// It's kept apart from the item's text, which a re-filing or a watchdog's
// re-check replaces. A question changes nothing else about its item.
//
// A question goes to the agent that filed the item, to one docket starts for
// it (a Helper), or, for anything an email wrote, to the locked-down email
// agent, which can only read.

// Who a question goes to (Talk.Via): one of these, or a helper's id.
const (
	ViaOwn   = "own"   // the session that filed the item
	ViaEmail = "email" // the locked-down email agent
)

// Where a question is (Talk.Status). An agent's answer has none.
const (
	AskWaiting  = "waiting"  // not with an agent yet
	AskSent     = "sent"     // an agent has it, or it's on its way there
	AskAnswered = "answered" // an answer came
	AskFailed   = "failed"   // it won't be answered (Error says why)
)

// IsHelper reports whether via is a helper's id.
func IsHelper(via string) bool { return strings.HasPrefix(via, "help-") }

// Talk is one message of an item's conversation.
type Talk struct {
	ID, ItemID, Who, Via, Text, SessionID, Machine, DeliveryID, Status, Error string
	CreatedAt, SentAt, AnsweredAt, SeenAt                                     int64
	Voice                                                                     bool // dictated: a word may be wrong
}

const talkSchema = `
CREATE TABLE IF NOT EXISTS talk (
  id TEXT PRIMARY KEY,
  item_id TEXT NOT NULL,
  who TEXT NOT NULL,
  via TEXT NOT NULL,
  text TEXT NOT NULL,
  session_id TEXT NOT NULL DEFAULT '',
  machine TEXT NOT NULL DEFAULT '',
  delivery_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  sent_at INTEGER NOT NULL DEFAULT 0,
  answered_at INTEGER NOT NULL DEFAULT 0,
  seen_at INTEGER NOT NULL DEFAULT 0,
  voice INTEGER NOT NULL DEFAULT 0,
  seq INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS talk_seq ON talk(seq);
CREATE INDEX IF NOT EXISTS talk_item ON talk(item_id);
CREATE INDEX IF NOT EXISTS talk_status ON talk(status);
CREATE INDEX IF NOT EXISTS talk_unseen ON talk(item_id) WHERE who='agent' AND seen_at=0;
CREATE TABLE IF NOT EXISTS helpers (
  id TEXT PRIMARY KEY,
  item_id TEXT NOT NULL,
  status TEXT NOT NULL,
  machine TEXT NOT NULL DEFAULT '',
  dir TEXT NOT NULL DEFAULT '',
  place TEXT NOT NULL DEFAULT '',
  session_name TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  attempts INTEGER NOT NULL DEFAULT 0,
  tries INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  started_at INTEGER NOT NULL DEFAULT 0,
  stopped_at INTEGER NOT NULL DEFAULT 0,
  reset_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS helpers_item ON helpers(item_id);
CREATE INDEX IF NOT EXISTS helpers_status ON helpers(status);
`

// upgradeTalk brings questions asked before conversations existed (the first
// Ask the agent) into theirs, so their answers still land there. Answered
// ones are in their item's text already.
func upgradeTalk(db *sql.DB) error {
	_, err := db.Exec(`INSERT OR IGNORE INTO talk(id, item_id, who, via, text, session_id, machine, delivery_id, status, created_at, sent_at, seq)
		SELECT d.id, d.item_id, 'you', 'own', d.question, d.session_id, d.machine, d.id, 'sent', d.created_at, d.created_at,
			(SELECT COALESCE(MAX(seq),0) FROM talk) + ROW_NUMBER() OVER (ORDER BY d.created_at, d.rowid) FROM deliveries d
		WHERE d.kind='ask' AND d.answered_at=0 AND d.status<>'dropped' AND NOT EXISTS (SELECT 1 FROM talk t WHERE t.delivery_id=d.id)`)
	return err
}

// nextSeq numbers messages in the order they were stored: their times are
// whole seconds, and their ids come from different machines' clocks.
const nextSeq = `(SELECT COALESCE(MAX(seq),0)+1 FROM talk)`

const talkCols = `id, item_id, who, via, text, session_id, machine, delivery_id, status, error, created_at, sent_at, answered_at, seen_at, voice`

func (s *Store) talk(where string, args ...any) ([]Talk, error) {
	rows, err := s.DB.Query(`SELECT `+talkCols+` FROM talk `+where+` ORDER BY seq`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Talk
	for rows.Next() {
		var t Talk
		if err := rows.Scan(&t.ID, &t.ItemID, &t.Who, &t.Via, &t.Text, &t.SessionID, &t.Machine, &t.DeliveryID, &t.Status, &t.Error, &t.CreatedAt, &t.SentAt, &t.AnsweredAt, &t.SeenAt, &t.Voice); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) bumpTalk() {
	s.DB.Exec(`INSERT INTO kv(k, v) VALUES ('talk:version', '1') ON CONFLICT(k) DO UPDATE SET v=CAST(CAST(v AS INTEGER)+1 AS TEXT)`)
}

// talkDigest changes when a conversation does, or when the session of a
// helper that's working on a question does (it starts waiting for the
// human, say, or its link arrives): open sheets refresh to show it.
func (s *Store) talkDigest() string {
	h := sha256.New()
	rows, err := s.DB.Query(`SELECT h.id, COALESCE(se.state,''), COALESCE(se.waiting_for,''), COALESCE(se.bridge_id,'') FROM helpers h JOIN sessions se ON se.id=h.session_id
		WHERE EXISTS (SELECT 1 FROM talk t WHERE t.via=h.id AND t.who='you' AND t.status IN ('waiting','sent')) ORDER BY h.id`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var id, state, waiting, bridge string
			rows.Scan(&id, &state, &waiting, &bridge)
			fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\n", id, state, waiting, bridge)
		}
		rows.Close()
	}
	return s.Get("talk:version") + "-" + fmt.Sprintf("%x", h.Sum(nil)[:4])
}

// TalkStamp changes when an item's conversation does, or when anything
// its sheet says about an unanswered question does.
func (s *Store) TalkStamp(itemID string) string {
	rows, err := s.DB.Query(`SELECT t.id, t.status, t.error, COALESCE(se.bridge_id,''), t.status IN ('waiting','sent'), COALESCE(d.status,''), COALESCE(d.method,''), COALESCE(d.error,''),
			COALESCE(h.status,''), COALESCE(h.error,''), COALESCE(h.machine,''), COALESCE(se.state,''), COALESCE(se.waiting_for,'')
		FROM talk t LEFT JOIN deliveries d ON d.id=t.delivery_id LEFT JOIN helpers h ON h.id=t.via LEFT JOIN sessions se ON se.id=h.session_id
		WHERE t.item_id=? ORDER BY t.seq`, itemID)
	if err != nil {
		return ""
	}
	defer rows.Close()
	sum, n := sha256.New(), 0
	for rows.Next() {
		var f [12]string
		var open bool
		rows.Scan(&f[0], &f[1], &f[2], &f[3], &open, &f[4], &f[5], &f[6], &f[7], &f[8], &f[9], &f[10], &f[11])
		if !open {
			clear(f[4:]) // where its agent is now says nothing about a question that's settled
		}
		fmt.Fprintf(sum, "%q\n", f)
		n++
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%x", sum.Sum(nil)[:6])
}

// AddTalk adds a message to its item's conversation.
func (s *Store) AddTalk(t Talk) error {
	if t.CreatedAt == 0 {
		t.CreatedAt = now()
	}
	_, err := s.DB.Exec(`INSERT INTO talk(`+talkCols+`, seq) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,`+nextSeq+`)`,
		t.ID, t.ItemID, t.Who, t.Via, t.Text, t.SessionID, t.Machine, t.DeliveryID, t.Status, t.Error, t.CreatedAt, t.SentAt, t.AnsweredAt, t.SeenAt, boolInt(t.Voice))
	if err == nil {
		s.bumpTalk()
	}
	return err
}

// TalkOn is an item's conversation, oldest first.
func (s *Store) TalkOn(itemID string) ([]Talk, error) { return s.talk(`WHERE item_id=?`, itemID) }

// GetTalk returns one message, or ok=false.
func (s *Store) GetTalk(id string) (Talk, bool) {
	ts, err := s.talk(`WHERE id=?`, id)
	if err != nil || len(ts) == 0 {
		return Talk{}, false
	}
	return ts[0], true
}

// Questions are the human's messages sent via an agent (any when "") that
// are at one of the given stages, oldest first.
func (s *Store) Questions(via string, statuses ...string) ([]Talk, error) {
	q, args := `WHERE who='you' AND status IN (`+placeholders(len(statuses))+`)`, []any{}
	for _, st := range statuses {
		args = append(args, st)
	}
	if via != "" {
		q += ` AND via=?`
		args = append(args, via)
	}
	return s.talk(q, args...)
}

// ClaimQuestion moves a question from one stage to another. It reports
// whether this call did (false: it had already moved on).
func (s *Store) ClaimQuestion(id, from, to, deliveryID, errText string) bool {
	t := now()
	res, err := s.DB.Exec(`UPDATE talk SET status=?, error=?, delivery_id=CASE WHEN ?<>'' THEN ? ELSE delivery_id END,
		sent_at=CASE WHEN ?='sent' THEN ? WHEN ?='waiting' THEN 0 ELSE sent_at END, seen_at=0 WHERE id=? AND who='you' AND status=?`,
		to, errText, deliveryID, deliveryID, to, t, to, id, from)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.bumpTalk()
	}
	return n > 0
}

// FailQuestions marks a helper's unanswered questions as failed.
func (s *Store) FailQuestions(via, why string) error {
	_, err := s.DB.Exec(`UPDATE talk SET status='failed', error=?, seen_at=0 WHERE who='you' AND via=? AND status IN ('waiting','sent')`, why, via)
	s.bumpTalk()
	return err
}

// Answer adds an agent's answer to the conversation and marks the questions
// it answers.
func (s *Store) Answer(a Talk, questions []Talk) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t := now()
	a.Who = "agent"
	if a.CreatedAt == 0 {
		a.CreatedAt = t
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO talk(`+talkCols+`, seq) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,`+nextSeq+`)`,
		a.ID, a.ItemID, a.Who, a.Via, a.Text, a.SessionID, a.Machine, "", "", "", a.CreatedAt, 0, 0, 0); err != nil {
		return err
	}
	for _, q := range questions {
		if _, err := tx.Exec(`UPDATE talk SET status='answered', error='', answered_at=? WHERE id=? AND who='you'`, t, q.ID); err != nil {
			return err
		}
		if q.DeliveryID != "" {
			if _, err := tx.Exec(`UPDATE deliveries SET answered_at=? WHERE id=? AND answered_at=0`, t, q.DeliveryID); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.bumpTalk()
	return nil
}

// TalkState is what an item's row says about its conversation.
type TalkState struct {
	Unseen  int   // answers you haven't opened
	Pending bool  // a question an agent is still on
	Failed  bool  // a question you haven't seen fail
	At      int64 // when its latest message was written
}

// TalkStates is the state of every conversation with something to show.
func (s *Store) TalkStates() map[string]TalkState {
	out := map[string]TalkState{}
	rows, err := s.DB.Query(`SELECT item_id, SUM(who='agent' AND seen_at=0), MAX(who='you' AND status IN ('waiting','sent')),
		MAX(who='you' AND status='failed' AND seen_at=0), MAX(created_at) FROM talk GROUP BY item_id`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var st TalkState
		if rows.Scan(&id, &st.Unseen, &st.Pending, &st.Failed, &st.At) == nil && (st.Unseen > 0 || st.Pending || st.Failed) {
			out[id] = st
		}
	}
	return out
}

// SeeTalk records that the human has seen the conversation up to and
// including the message with id upTo (what their screen showed, so an
// answer that arrived since still counts as new).
func (s *Store) SeeTalk(itemID, upTo string) error {
	res, err := s.DB.Exec(`UPDATE talk SET seen_at=? WHERE item_id=? AND seen_at=0 AND (who='agent' OR status='failed')
		AND seq <= (SELECT seq FROM talk u WHERE u.id=? AND u.item_id=talk.item_id)`,
		now(), itemID, upTo)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.bumpTalk()
	}
	return nil
}

// ---- helpers: the agents docket starts to answer a question -----------------

// A helper's status.
const (
	HelpQueued   = "queued"   // waiting for a place to run
	HelpAway     = "away"     // waiting for a laptop to wake up
	HelpStarting = "starting" // its session is being started
	HelpRunning  = "running"  // its session has reported in (it may be idle, or ended and resumable)
	HelpFailed   = "failed"   // it couldn't start, or ended without answering
)

// Helper is an agent session docket started to answer questions about one
// item.
type Helper struct {
	ID, ItemID, Status, Machine, Dir, Place, SessionName, SessionID, Error string
	Attempts                                                               int // sessions started, ever (each gets its own name)
	Tries                                                                  int // sessions started since the human last asked
	CreatedAt, UpdatedAt, StartedAt, StoppedAt                             int64
	ResetAt                                                                int64 // the human asked for a fresh try: earlier failed starts no longer count
}

const helperCols = `id, item_id, status, machine, dir, place, session_name, session_id, error, attempts, tries, created_at, updated_at, started_at, stopped_at, reset_at`

func scanHelper(sc interface{ Scan(...any) error }) (Helper, error) {
	var h Helper
	err := sc.Scan(&h.ID, &h.ItemID, &h.Status, &h.Machine, &h.Dir, &h.Place, &h.SessionName, &h.SessionID, &h.Error, &h.Attempts, &h.Tries, &h.CreatedAt, &h.UpdatedAt, &h.StartedAt, &h.StoppedAt, &h.ResetAt)
	return h, err
}

// AddHelper stores a new helper.
func (s *Store) AddHelper(h Helper) error {
	t := now()
	_, err := s.DB.Exec(`INSERT INTO helpers(`+helperCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		h.ID, h.ItemID, h.Status, h.Machine, h.Dir, h.Place, h.SessionName, h.SessionID, h.Error, h.Attempts, h.Tries, t, t, h.StartedAt, h.StoppedAt, h.ResetAt)
	if err == nil {
		s.bumpTalk()
	}
	return err
}

// GetHelper returns the helper, or ok=false.
func (s *Store) GetHelper(id string) (Helper, bool, error) {
	h, err := scanHelper(s.DB.QueryRow(`SELECT `+helperCols+` FROM helpers WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Helper{}, false, nil
	}
	return h, err == nil, err
}

// EditHelper changes a helper in one transaction. An error from fn cancels
// the change.
func (s *Store) EditHelper(id string, fn func(*Helper) error) (Helper, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return Helper{}, err
	}
	defer tx.Rollback()
	h, err := scanHelper(tx.QueryRow(`SELECT `+helperCols+` FROM helpers WHERE id=?`, id))
	if err != nil {
		return Helper{}, fmt.Errorf("no such helper: %w", err)
	}
	if err := fn(&h); err != nil {
		return h, err
	}
	h.UpdatedAt = now()
	if _, err := tx.Exec(`UPDATE helpers SET status=?, machine=?, dir=?, place=?, session_name=?, session_id=?, error=?, attempts=?, tries=?, updated_at=?, started_at=?, stopped_at=?, reset_at=? WHERE id=?`,
		h.Status, h.Machine, h.Dir, h.Place, h.SessionName, h.SessionID, h.Error, h.Attempts, h.Tries, h.UpdatedAt, h.StartedAt, h.StoppedAt, h.ResetAt, h.ID); err != nil {
		return h, err
	}
	if err := tx.Commit(); err != nil {
		return h, err
	}
	s.bumpTalk()
	return h, nil
}

func (s *Store) helperList(where string, args ...any) ([]Helper, error) {
	rows, err := s.DB.Query(`SELECT `+helperCols+` FROM helpers `+where+` ORDER BY created_at, rowid`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Helper
	for rows.Next() {
		h, err := scanHelper(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// Helpers lists helpers with any of the statuses, oldest first.
func (s *Store) Helpers(statuses ...string) ([]Helper, error) {
	var args []any
	for _, st := range statuses {
		args = append(args, st)
	}
	return s.helperList(`WHERE status IN (`+placeholders(len(statuses))+`)`, args...)
}

// HelpersOn lists an item's helpers, oldest first.
func (s *Store) HelpersOn(itemID string) ([]Helper, error) {
	return s.helperList(`WHERE item_id=?`, itemID)
}

// HelperSessionSeen ties a session to the helper it was started as, the
// first time it reports in. Only the current run counts: a session from an
// earlier try isn't the helper any more.
func (s *Store) HelperSessionSeen(id, sessionID, machine, run string) error {
	h, ok, err := s.GetHelper(id)
	if err != nil || !ok || sessionID == "" || h.SessionID != "" || run != h.SessionName {
		return err
	}
	_, err = s.EditHelper(id, func(x *Helper) error {
		if x.SessionID != "" || run != x.SessionName {
			return nil
		}
		x.SessionID = sessionID
		if machine != "" {
			x.Machine = machine
		}
		x.Status, x.Error = HelpRunning, ""
		return nil
	})
	return err
}

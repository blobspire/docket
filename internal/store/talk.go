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
// it (a Helper, see helpers.go), or, for anything an email wrote, to the
// locked-down email agent, which can only read.
//
// Who is known to have received a question (Had) decides two things: only
// they can answer it, and once anyone has it, docket never hands it to
// another agent unless the human asks it to try again.

// Who a question goes to (Talk.Via): one of these, or a helper's id.
const (
	ViaOwn   = "own"   // the session that filed the item
	ViaEmail = "email" // the locked-down email agent
)

// Where a question is (Talk.Status). An agent's answer has none.
const (
	AskWaiting  = "waiting"  // not with an agent yet
	AskSent     = "sent"     // an agent has it (Had says which), or it's on its way to one
	AskAnswered = "answered" // an answer came
	AskFailed   = "failed"   // no answer is expected (Error says why); one can still come late
)

// IsHelper reports whether via is a helper's id.
func IsHelper(via string) bool { return strings.HasPrefix(via, "help-") }

// Talk is one message of an item's conversation.
type Talk struct {
	ID, ItemID, Who, Via, Text, SessionID, Machine, DeliveryID, Run, Had, Past, Status, Error string
	CreatedAt, AskedAt, SentAt, GotAt, AnsweredAt, SeenAt                                     int64 // AskedAt: when the human last asked it (again)
	Voice                                                                                     bool  // dictated: a word may be wrong
}

// A question's Run is the helper's run it's with (or on its way to). Had
// lists the sessions and runs known to have received it, each between
// spaces, and GotAt is when docket last heard that one did. Past is what
// Had held before the human asked to try again.

// HadBy reports whether any of these sessions or runs is known to have
// received the question, since the human last asked it.
func (t Talk) HadBy(keys ...string) bool { return anyIn(t.Had, keys) }

// EverHadBy is HadBy, before the human asked to try again too: any of them
// may answer it.
func (t Talk) EverHadBy(keys ...string) bool { return anyIn(t.Had, keys) || anyIn(t.Past, keys) }

func anyIn(list string, keys []string) bool {
	for _, k := range keys {
		if k != "" && strings.Contains(list, " "+k+" ") {
			return true
		}
	}
	return false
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
  run TEXT NOT NULL DEFAULT '',
  had TEXT NOT NULL DEFAULT '',
  past TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  sent_at INTEGER NOT NULL DEFAULT 0,
  got_at INTEGER NOT NULL DEFAULT 0,
  answered_at INTEGER NOT NULL DEFAULT 0,
  seen_at INTEGER NOT NULL DEFAULT 0,
  voice INTEGER NOT NULL DEFAULT 0,
  asked_at INTEGER NOT NULL DEFAULT 0,
  seq INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS talk_seq ON talk(seq);
CREATE INDEX IF NOT EXISTS talk_item ON talk(item_id);
CREATE INDEX IF NOT EXISTS talk_via ON talk(via, status);
CREATE INDEX IF NOT EXISTS talk_status ON talk(status);
CREATE INDEX IF NOT EXISTS talk_unseen ON talk(item_id) WHERE who='agent' AND seen_at=0;
CREATE TABLE IF NOT EXISTS helpers (
  id TEXT PRIMARY KEY,
  item_id TEXT NOT NULL,
  status TEXT NOT NULL,
  machine TEXT NOT NULL DEFAULT '',
  dir TEXT NOT NULL DEFAULT '',
  place TEXT NOT NULL DEFAULT '',
  run TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  runs INTEGER NOT NULL DEFAULT 0,
  tries INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  started_at INTEGER NOT NULL DEFAULT 0,
  reset_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS helpers_item ON helpers(item_id);
CREATE INDEX IF NOT EXISTS helpers_status ON helpers(status);
CREATE TABLE IF NOT EXISTS helper_runs (
  name TEXT PRIMARY KEY,
  helper_id TEXT NOT NULL,
  machine TEXT NOT NULL,
  session_id TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL,
  only_idle INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  raised_at INTEGER NOT NULL DEFAULT 0,
  raises INTEGER NOT NULL DEFAULT 0,
  stop_at INTEGER NOT NULL DEFAULT 0,
  tried_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS helper_runs_helper ON helper_runs(helper_id);
CREATE INDEX IF NOT EXISTS helper_runs_state ON helper_runs(state);
CREATE INDEX IF NOT EXISTS helper_runs_session ON helper_runs(session_id);
`

// inTx runs fn in one transaction, which an error rolls back. fn must not
// use the store: the transaction holds its only connection.
func (s *Store) inTx(fn func(tx *sql.Tx) error) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// changed runs a write that changes conversations (or the helpers in them),
// and bumps the version pages refresh on. It reports whether it changed
// anything.
func (s *Store) changed(q string, args ...any) bool {
	res, err := s.DB.Exec(q, args...)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.bumpTalk()
	}
	return n > 0
}

// upgradeTalk brings questions asked before conversations existed (the first
// Ask the agent) into theirs, once, so their answers still land there.
// Answered ones are in their item's text already.
func upgradeTalk(db *sql.DB) error {
	return (&Store{DB: db}).inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT OR IGNORE INTO kv(k, v) VALUES ('upgrade:talk', '1')`)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil // done already
		}
		const old = `d.kind='ask' AND d.answered_at=0 AND d.status<>'dropped' AND d.talk_id=''`
		if _, err := tx.Exec(`INSERT OR IGNORE INTO talk(id, item_id, who, via, text, session_id, machine, delivery_id, had, status, created_at, asked_at, sent_at, got_at, seq)
			SELECT d.id, d.item_id, 'you', 'own', d.question, d.session_id, d.machine, d.id, CASE WHEN d.status='confirmed' THEN ' ' || d.session_id || ' ' ELSE '' END,
				'sent', d.created_at, d.created_at, d.created_at, COALESCE(d.confirmed_at,0), (SELECT COALESCE(MAX(seq),0) FROM talk) + ROW_NUMBER() OVER (ORDER BY d.created_at, d.rowid)
			FROM deliveries d WHERE ` + old); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE deliveries AS d SET talk_id=d.id WHERE ` + old); err != nil {
			return err
		}
		// Old ones are over, and that's not news: an agent has had it for a
		// day, or it hasn't reached one in a week. (A late answer still lands.)
		if _, err := failQuestions(tx, "it was never answered", `(had<>'' AND MAX(sent_at, got_at) < ?) OR asked_at < ?`, now()-24*3600, now()-7*24*3600); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE talk SET seen_at=? WHERE status='failed'`, now())
		return err
	})
}

// nextSeq numbers messages in the order they were stored: their times are
// whole seconds, and their ids come from different machines' clocks.
const nextSeq = `(SELECT COALESCE(MAX(seq),0)+1 FROM talk)`

const talkCols = `id, item_id, who, via, text, session_id, machine, delivery_id, run, had, past, status, error, created_at, asked_at, sent_at, got_at, answered_at, seen_at, voice`

func insertTalk(tx *sql.Tx, verb string, t Talk) error {
	if t.CreatedAt == 0 {
		t.CreatedAt = now()
	}
	t.AskedAt = max(t.AskedAt, t.CreatedAt)
	_, err := tx.Exec(verb+` INTO talk(`+talkCols+`, seq) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,`+nextSeq+`)`,
		t.ID, t.ItemID, t.Who, t.Via, t.Text, t.SessionID, t.Machine, t.DeliveryID, t.Run, t.Had, t.Past, t.Status, t.Error, t.CreatedAt, t.AskedAt, t.SentAt, t.GotAt, t.AnsweredAt, t.SeenAt, boolInt(t.Voice))
	return err
}

func (s *Store) talk(where string, args ...any) ([]Talk, error) {
	rows, err := s.DB.Query(`SELECT `+talkCols+` FROM talk `+where+` ORDER BY seq`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Talk
	for rows.Next() {
		var t Talk
		if err := rows.Scan(&t.ID, &t.ItemID, &t.Who, &t.Via, &t.Text, &t.SessionID, &t.Machine, &t.DeliveryID, &t.Run, &t.Had, &t.Past, &t.Status, &t.Error,
			&t.CreatedAt, &t.AskedAt, &t.SentAt, &t.GotAt, &t.AnsweredAt, &t.SeenAt, &t.Voice); err != nil {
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
// human, say): the lists refresh to show it.
func (s *Store) talkDigest() string {
	sum := sha256.New()
	rows, err := s.DB.Query(`SELECT DISTINCT h.id, COALESCE(se.state,'') FROM talk t JOIN helpers h ON h.id=t.via JOIN sessions se ON se.id=h.session_id
		WHERE t.status IN ('waiting','sent') ORDER BY h.id`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var id, state string
			rows.Scan(&id, &state)
			fmt.Fprintf(sum, "%q %q\n", id, state)
		}
		rows.Close()
	}
	return s.Get("talk:version") + "-" + fmt.Sprintf("%x", sum.Sum(nil)[:4])
}

// ItemStamp changes when an item or its conversation does, or when anything
// its sheet says about an unanswered question does.
func (s *Store) ItemStamp(itemID string) string {
	var it [5]string
	s.DB.QueryRow(`SELECT status, updated_at, COALESCE(snoozed_until,0), stashed_at, (SELECT COUNT(*) FROM evidence e WHERE e.item_id=i.id)
		FROM items i WHERE id=?`, itemID).Scan(&it[0], &it[1], &it[2], &it[3], &it[4])
	rows, err := s.DB.Query(`SELECT t.id, t.status, t.error, COALESCE(se.bridge_id,''), t.status IN ('waiting','sent'), t.had, COALESCE(d.status,''), COALESCE(d.method,''), COALESCE(d.error,''),
			COALESCE(h.status,''), COALESCE(h.error,''), COALESCE(h.machine,''), COALESCE(se.state,''), COALESCE(se.waiting_for,'')
		FROM talk t LEFT JOIN deliveries d ON d.id=t.delivery_id LEFT JOIN helpers h ON h.id=t.via LEFT JOIN sessions se ON se.id=h.session_id
		WHERE t.item_id=? ORDER BY t.seq`, itemID)
	if err != nil {
		return ""
	}
	defer rows.Close()
	sum := sha256.New()
	fmt.Fprintf(sum, "%q\n", it)
	for rows.Next() {
		var f [13]string
		var open bool
		rows.Scan(&f[0], &f[1], &f[2], &f[3], &open, &f[4], &f[5], &f[6], &f[7], &f[8], &f[9], &f[10], &f[11], &f[12])
		if !open {
			clear(f[4:]) // where its agent is now says nothing about a question that's settled
		}
		fmt.Fprintf(sum, "%q\n", f)
	}
	return fmt.Sprintf("%x", sum.Sum(nil)[:6])
}

// AddTalk adds a message to its item's conversation.
func (s *Store) AddTalk(t Talk) error {
	err := s.inTx(func(tx *sql.Tx) error { return insertTalk(tx, `INSERT`, t) })
	if err == nil {
		s.bumpTalk()
	}
	return err
}

// AskOwn adds a question for the session that filed its item, together with
// the delivery that carries it.
func (s *Store) AskOwn(q Talk, d Delivery) error {
	q.DeliveryID, d.TalkID = d.ID, q.ID
	q.Status, q.SentAt = AskSent, now()
	err := s.inTx(func(tx *sql.Tx) error {
		if err := insertTalk(tx, `INSERT`, q); err != nil {
			return err
		}
		return insertDelivery(tx, d)
	})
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

// TakeQuestion marks a waiting question as being worked on (the email agent,
// which runs inside docket). It reports whether this call did.
func (s *Store) TakeQuestion(id string) bool {
	return s.changed(`UPDATE talk SET status='sent', sent_at=? WHERE id=? AND who='you' AND status='waiting'`, now(), id)
}

// PutBackQuestion undoes TakeQuestion: nothing came of it.
func (s *Store) PutBackQuestion(id string) bool {
	return s.changed(`UPDATE talk SET status='waiting', sent_at=0 WHERE id=? AND who='you' AND status='sent'`, id)
}

// failQuestions gives up on the unanswered questions that match, and takes
// back whatever still carries them: docket doesn't hand out a question it
// has said failed, unless the human asks it to. If one got there anyway, a
// receipt says so (gotQuestion).
func failQuestions(tx *sql.Tx, why, where string, args ...any) (int64, error) {
	where = `who='you' AND status IN ('waiting','sent') AND (` + where + `)`
	if _, err := tx.Exec(`UPDATE deliveries SET status='dropped', error=? WHERE status IN ('pending','sent') AND talk_id<>'' AND talk_id IN (SELECT id FROM talk WHERE `+where+`)`,
		append([]any{why}, args...)...); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`UPDATE talk SET status='failed', error=?, seen_at=0 WHERE `+where, append([]any{why}, args...)...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) failQuestions(why, where string, args ...any) bool {
	n := int64(0)
	err := s.inTx(func(tx *sql.Tx) (err error) {
		n, err = failQuestions(tx, why, where, args...)
		return err
	})
	if err != nil || n == 0 {
		return false
	}
	s.bumpTalk()
	return true
}

// FailQuestion gives up on an unanswered question. It reports whether this
// call did.
func (s *Store) FailQuestion(id, why string) bool { return s.failQuestions(why, `id=?`, id) }

// RetryQuestion sends a failed question again, because the human asked to:
// nothing else hands out one that an agent may have. Only one of two presses
// at once does. A helper gets a full set of tries, on every machine, and a
// new session: its last one is stopped. But one that's working on something
// else keeps going, and gets this as a follow-up.
func (s *Store) RetryQuestion(id string) bool {
	did := false
	err := s.inTx(func(tx *sql.Tx) error {
		var via string
		if err := tx.QueryRow(`SELECT via FROM talk WHERE id=?`, id).Scan(&via); err != nil {
			return err
		}
		res, err := tx.Exec(`UPDATE talk SET status='waiting', error='', delivery_id='', run='', asked_at=?, sent_at=0, got_at=0, seen_at=0, past=past || had, had='' WHERE id=? AND who='you' AND status='failed'`, now(), id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		did = true
		if _, err := tx.Exec(`UPDATE deliveries SET status='dropped', error='it was asked again' WHERE talk_id=? AND status IN ('pending','sent')`, id); err != nil || !IsHelper(via) {
			return err
		}
		if err := freshTries(tx, via); err != nil {
			return err
		}
		h, err := getHelper(tx, via)
		if err != nil || h.Run == "" {
			return err
		}
		var working int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM talk WHERE via=? AND who='you' AND status='sent' AND had<>''`, via).Scan(&working); err != nil || working > 0 {
			return err
		}
		return leaveRun(tx, h)
	})
	if err != nil || !did {
		return false
	}
	s.bumpTalk()
	return true
}

// gotQuestion records that a delivery reached a session (sid, if it said
// which). If that's how its question was last handed out, the question is
// that session's, even if docket had stopped waiting for it. If it's been
// asked again since, it stays with whoever has it now: this only lets the
// earlier one's answer count.
func gotQuestion(tx *sql.Tx, deliveryID, talkID, deliveredTo, sid string) error {
	var current, had string
	if err := tx.QueryRow(`SELECT delivery_id, had FROM talk WHERE id=?`, talkID).Scan(&current, &had); errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	col := "had"
	if current != deliveryID {
		col = "past"
	}
	for _, k := range []string{deliveredTo, sid} {
		if k == "" {
			continue
		}
		if _, err := tx.Exec(`UPDATE talk SET `+col+`=CASE WHEN `+col+`='' THEN ' ' ELSE `+col+` END || ? || ' ' WHERE id=? AND instr(`+col+`, ' ' || ? || ' ')=0`, k, talkID, k); err != nil {
			return err
		}
	}
	if col == "past" || had != "" {
		return nil // not its turn, or it's had it all along
	}
	_, err := tx.Exec(`UPDATE talk SET got_at=?, error=CASE WHEN status='failed' THEN '' ELSE error END, status=CASE WHEN status='failed' THEN 'sent' ELSE status END WHERE id=?`, now(), talkID)
	return err
}

// Answer adds an agent's answer to the conversation and marks the questions
// it answers. Adding the same answer again changes nothing.
func (s *Store) Answer(a Talk, questions []Talk) error {
	a.Who = "agent"
	err := s.inTx(func(tx *sql.Tx) error {
		if err := insertTalk(tx, `INSERT OR IGNORE`, a); err != nil {
			return err
		}
		t := now()
		for _, q := range questions {
			if _, err := tx.Exec(`UPDATE talk SET status='answered', error='', answered_at=? WHERE id=? AND who='you'`, t, q.ID); err != nil {
				return err
			}
			// Whatever still carries it has nothing left to say.
			if _, err := tx.Exec(`UPDATE deliveries SET answered_at=?, status=CASE WHEN status IN ('pending','sent') THEN 'dropped' ELSE status END WHERE talk_id=? AND answered_at=0`, t, q.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		s.bumpTalk()
	}
	return err
}

// CallOff moves an idea to next, where nothing works on it, because the
// human called that work off (unless ok says it can't be now). If docket
// started a run for it, and that's what has it, the run is stopped, and kept
// after that so nothing reaches it again (CalledOff), whatever its session's
// id is by then. Everything on its way to it is taken back, and its
// unanswered questions fail. A session docket didn't start only loses the
// idea: the rest of what it's doing is its own. It's all one step, from how
// things are now. It returns the idea as it was, and whether a run was
// called off.
func (s *Store) CallOff(id, next, why string, ok func(Idea) error) (was Idea, stop bool, err error) {
	err = s.inTx(func(tx *sql.Tx) error {
		if _, err := editIdea(tx, id, func(i *Idea) error {
			if was = *i; ok != nil {
				if err := ok(*i); err != nil {
					return err
				}
			}
			i.Status, i.SessionID, i.Error = next, "", ""
			return nil
		}); err != nil {
			return err
		}
		run, sid := was.SessionName, ""
		if was.SessionID != "" {
			var idea string
			switch err := tx.QueryRow(`SELECT idea FROM sessions WHERE id=?`, was.SessionID).Scan(&idea); {
			case err != nil && !errors.Is(err, sql.ErrNoRows):
				return err
			case err == nil && idea != id:
				return nil // it took the idea up by itself
			case err == nil:
				if sid = was.SessionID; run == "" {
					run = id
				}
			}
		}
		if run == "" {
			return nil
		}
		stop = true
		t := now()
		if _, err := tx.Exec(`INSERT INTO helper_runs(name, helper_id, machine, session_id, state, created_at, raised_at, stop_at) VALUES (?,?,?,?,'stop',?,?,?) ON CONFLICT(name) DO NOTHING`,
			run, id, was.Machine, sid, t, t, t); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE starts SET status='expired', error=? WHERE op='start' AND name=? AND status='pending'`, why, run); err != nil {
			return err
		}
		const its = `session_id IN (SELECT id FROM sessions WHERE idea=? AND (id=? OR run=?))`
		if _, err := failQuestions(tx, why, its, id, sid, run); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE deliveries SET status='dropped', error=? WHERE status IN ('pending','sent') AND `+its, why, id, sid, run)
		return err
	})
	if err != nil {
		return was, false, err
	}
	s.bumpTalk()
	s.bumpIdeas()
	return was, stop, nil
}

// CalledOff reports a session whose work on its idea the human called off.
func (s *Store) CalledOff(x Session) bool {
	if x.Idea == "" || IsHelper(x.Idea) {
		return false
	}
	if x.Run == "" { // what it's told docket before
		s.DB.QueryRow(`SELECT run FROM sessions WHERE id=? AND idea=?`, x.ID, x.Idea).Scan(&x.Run)
	}
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM helper_runs WHERE helper_id=? AND (session_id<>'' AND session_id=? OR name=?)`, x.Idea, x.ID, x.Run).Scan(&n)
	return n > 0
}

// SweepQuestions is the backstop that leaves no question hanging: it gives
// up on one an agent has had for `had` without answering, and on one that
// still hasn't reached an agent after `unsent` (seconds), counting from when
// it was last asked. A late answer still lands.
func (s *Store) SweepQuestions(had, unsent int64) {
	t := now()
	s.failQuestions("no answer after a day (it can still come)", `status='sent' AND (had<>'' OR via='email') AND MAX(sent_at, got_at) < ?`, t-had)
	s.failQuestions("it didn't reach an agent in a week", `had='' AND asked_at < ?`, t-unsent)
}

// TalkState is what an item's row says about its conversation.
type TalkState struct {
	Unseen  int   // answers you haven't opened
	Pending bool  // a question an agent is still on
	Failed  bool  // a question you haven't seen fail
	At      int64 // when the latest of those was written
}

// TalkStates is the state of every conversation with something to show. It
// runs on every page, so it reads only those messages (each by an index).
func (s *Store) TalkStates() map[string]TalkState {
	out := map[string]TalkState{}
	rows, err := s.DB.Query(`SELECT item_id, 1, 0, 0, created_at FROM talk WHERE who='agent' AND seen_at=0
		UNION ALL SELECT item_id, 0, 1, 0, created_at FROM talk WHERE status IN ('waiting','sent') AND who='you'
		UNION ALL SELECT item_id, 0, 0, 1, created_at FROM talk WHERE status='failed' AND who='you' AND seen_at=0`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var unseen, pending, failed int
		var at int64
		if rows.Scan(&id, &unseen, &pending, &failed, &at) != nil {
			continue
		}
		st := out[id]
		st.Unseen += unseen
		st.Pending, st.Failed, st.At = st.Pending || pending > 0, st.Failed || failed > 0, max(st.At, at)
		out[id] = st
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

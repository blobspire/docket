package store

import (
	"database/sql"
)

// An email's builds are the runs docket starts once the human says to build
// what it proposed from an email. Each is recorded as it's started, with
// the proposal whose go-ahead it's for and the machine it's on. When the
// human takes that go-ahead back, those runs are what's called off: whatever
// has the idea by then, and nothing else it has had (research, an agent that
// took it up, that agent's own plan).
const buildsSchema = `
CREATE TABLE IF NOT EXISTS email_builds (
  run TEXT PRIMARY KEY,
  idea_id TEXT NOT NULL,
  item_id TEXT NOT NULL,
  machine TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS email_builds_item ON email_builds(item_id);
`

// emailProposal is whether an idea (d) is on the proposal docket filed from
// its email. Every run it has had is then a build of that: anything else the
// idea is used for gives it another item, or none.
const emailProposal = `d.dictation_id='' AND d.reason LIKE '` + EmailIdeaMark + `%' AND EXISTS (SELECT 1 FROM items i WHERE i.id=d.item_id AND i.source='email' AND i.session_id='')`

// upgradeBuilds records the builds that were under way before docket kept
// track of them, once. (Not where an agent has taken the idea since: that
// replaced the machine the build is on.)
func upgradeBuilds(db *sql.DB) error {
	return (&Store{DB: db}).inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT OR IGNORE INTO kv(k, v) VALUES ('upgrade:builds', '1')`)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil // done already
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO email_builds(run, idea_id, item_id, machine, created_at)
			SELECT d.session_name, d.id, d.item_id, d.machine, d.started_at FROM ideas d
			WHERE d.session_name<>'' AND ` + emailProposal + ` AND NOT EXISTS (SELECT 1 FROM sessions s WHERE s.id=d.session_id AND s.idea<>d.id)`); err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE sessions SET run=(SELECT d.session_name FROM ideas d WHERE d.id=sessions.idea)
			WHERE run='' AND EXISTS (SELECT 1 FROM ideas d JOIN email_builds b ON b.run=d.session_name WHERE d.id=sessions.idea AND d.session_id=sessions.id)`); err != nil {
			return err
		}
		// Build it chosen again on shipped work, before docket built such
		// work again, did nothing then: it doesn't start a build now, perhaps
		// days later. (Choosing it again does.)
		_, err = tx.Exec(`UPDATE ideas SET ended_at=(SELECT i.answered_at FROM items i WHERE i.id=ideas.item_id)
			WHERE id IN (SELECT d.id FROM ideas d WHERE d.status=? AND `+emailProposal+`
				AND EXISTS (SELECT 1 FROM items i WHERE i.id=d.item_id AND i.status='answered' AND i.answered_at>d.ended_at))`, IdeaBuilt)
		return err
	})
}

// ClaimIdea is EditIdea for starting a run of an idea. If the idea is on the
// proposal docket filed from its email, the run is recorded as a build of
// that, in the same step.
func (s *Store) ClaimIdea(id string, fn func(*Idea) error) (Idea, error) {
	var i Idea
	err := s.inTx(func(tx *sql.Tx) (err error) {
		if i, err = editIdea(tx, id, fn); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO email_builds(run, idea_id, item_id, machine, created_at)
			SELECT d.session_name, d.id, d.item_id, d.machine, ? FROM ideas d WHERE d.id=? AND `+emailProposal, now(), id)
		return err
	})
	if err != nil {
		return i, err
	}
	s.bumpIdeas()
	return i, nil
}

// QueueBuild queues the build of it, the proposal docket filed for an email's
// idea, if the go-ahead in it still stands and nothing has moved the idea on.
// It's one step: an Undo either comes first, or finds the build queued.
func (s *Store) QueueBuild(i Idea, it Item) error {
	err := s.inTx(func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM items WHERE id=? AND status='answered' AND answer=? AND answered_at=?`, it.ID, it.Answer, it.AnsweredAt).Scan(&n); err != nil || n == 0 {
			return err
		}
		_, err := editIdea(tx, i.ID, func(x *Idea) error {
			if x.Status == i.Status && x.ItemID == it.ID && x.SessionID == i.SessionID {
				x.Status, x.Route, x.SessionID, x.Error = IdeaQueued, "build", "", ""
			}
			return nil
		})
		return err
	})
	s.bumpIdeas()
	return err
}

// EmailIdeasToBuild lists the ideas docket filed from email that a go-ahead
// on their proposal would build: the ones not built yet, and the ones it was
// given for again after they were.
func (s *Store) EmailIdeasToBuild() ([]Idea, error) {
	return s.ideaList(`WHERE dictation_id='' AND reason LIKE ? AND (status=? OR status=? AND
		EXISTS (SELECT 1 FROM items i WHERE i.id=ideas.item_id AND i.status='answered' AND i.answered_at>ideas.ended_at)) ORDER BY created_at`,
		EmailIdeaMark+"%", IdeaProposed, IdeaBuilt)
}

// CallOff takes back the human's go-ahead for item, the proposal docket
// filed for an email's idea, in one step. edit changes the idea, or says why
// it can't be changed now. Every build docket started on that go-ahead is to
// be stopped, and is kept after that, so nothing reaches it again, whatever
// its session's id is by then (CalledOff). What's on its way to one is taken
// back: a start its laptop hasn't picked up, its messages, and its unanswered
// questions, which fail. It returns the builds it called off, latest first.
func (s *Store) CallOff(ideaID, item, why string, edit func(*Idea) error) ([]Run, error) {
	var off []Run
	err := s.inTx(func(tx *sql.Tx) error {
		if _, err := editIdea(tx, ideaID, edit); err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT run, machine, COALESCE((SELECT s.id FROM sessions s WHERE s.idea=b.idea_id AND s.run=b.run ORDER BY s.last_event_at DESC LIMIT 1), '')
			FROM email_builds b WHERE item_id=? AND idea_id=? AND run NOT IN (SELECT name FROM helper_runs) ORDER BY b.rowid DESC`, item, ideaID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r := Run{HelperID: ideaID}
			if err := rows.Scan(&r.Name, &r.Machine, &r.SessionID); err != nil {
				return err
			}
			off = append(off, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		t := now()
		for _, r := range off {
			if _, err := tx.Exec(`INSERT INTO helper_runs(name, helper_id, machine, session_id, state, created_at, raised_at, stop_at) VALUES (?,?,?,?,'stop',?,?,?)`,
				r.Name, ideaID, r.Machine, r.SessionID, t, t, t); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE starts SET status='expired', error=? WHERE op='start' AND name=? AND status='pending'`, why, r.Name); err != nil {
				return err
			}
			const its = `session_id IN (SELECT id FROM sessions WHERE idea=? AND run=?)`
			if _, err := failQuestions(tx, why, its, ideaID, r.Name); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE deliveries SET status='dropped', error=? WHERE status IN ('pending','sent') AND `+its, why, ideaID, r.Name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.bumpTalk()
	s.bumpIdeas()
	return off, nil
}

// CalledOff reports a session of a build that was called off. It's known by
// its run: its id can change (/clear gives it a new one).
func (s *Store) CalledOff(x Session) bool {
	if x.Idea == "" || IsHelper(x.Idea) {
		return false
	}
	if x.Run == "" { // what it's told docket before
		s.DB.QueryRow(`SELECT run FROM sessions WHERE id=? AND idea=?`, x.ID, x.Idea).Scan(&x.Run)
	}
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM helper_runs WHERE helper_id=? AND name=?`, x.Idea, x.Run).Scan(&n)
	return n > 0
}

// IsOwnEmailBuild reports whether the idea's run is a build docket started
// on your approval of its email's proposal, and the idea is still that
// build's: not an agent's session that took it up since.
func (s *Store) IsOwnEmailBuild(i Idea) bool {
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM email_builds b WHERE b.run=? AND b.run<>'' AND b.idea_id=?
		AND (?='' OR EXISTS (SELECT 1 FROM sessions s WHERE s.id=? AND s.run=b.run))`,
		i.SessionName, i.ID, i.SessionID, i.SessionID).Scan(&n)
	return n > 0
}

// TouchIdea notes that you (on the Ideas page) or an agent acted on an idea:
// an Undo of an earlier put-away then leaves it as it is.
func (s *Store) TouchIdea(id string) {
	s.DB.Exec(`INSERT INTO kv(k, v) VALUES (?, '1') ON CONFLICT(k) DO UPDATE SET v=CAST(CAST(v AS INTEGER)+1 AS TEXT)`, ideaTouchedKey+id)
}

// IdeaTouches is how many times TouchIdea was called for it.
func (s *Store) IdeaTouches(id string) string { return s.Get(ideaTouchedKey + id) }

const ideaTouchedKey = "idea:touched:"

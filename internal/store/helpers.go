package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// Helpers are the agents docket starts to answer questions about one item.
//
// A helper works through runs: each is one session docket starts, under its
// own name ("help-abcdefgh-2"). A run is recorded before it's started and
// kept until it's known to be stopped, so a session can't be forgotten.
// Every step below that moves a run or its questions is one transaction:
// docket can stop anywhere and carry on from a state that makes sense.

// ClosedBy, with an item's id, is the helper that closed it for another agent.
const ClosedBy = "closed-by:"

// A helper's status.
const (
	HelpQueued   = "queued"   // waiting for a place to run
	HelpAway     = "away"     // waiting for a laptop to wake up
	HelpStarting = "starting" // its run is being started
	HelpRunning  = "running"  // its run's session has reported in (it may be idle, or ended and resumable)
	HelpFailed   = "failed"   // its run didn't start, or there's nowhere to run it
)

// Helper is an agent docket started to answer questions about one item.
type Helper struct {
	ID, ItemID, Status, Machine, Dir, Place, Run, SessionID, Error string
	Runs                                                           int // runs started, ever (each gets its own name)
	Tries                                                          int // runs started since the human last asked
	CreatedAt, UpdatedAt, StartedAt                                int64
	ResetAt                                                        int64 // when the human last asked: earlier failed starts no longer count
}

const helperCols = `id, item_id, status, machine, dir, place, run, session_id, error, runs, tries, created_at, updated_at, started_at, reset_at`

func scanHelper(sc interface{ Scan(...any) error }) (Helper, error) {
	var h Helper
	err := sc.Scan(&h.ID, &h.ItemID, &h.Status, &h.Machine, &h.Dir, &h.Place, &h.Run, &h.SessionID, &h.Error, &h.Runs, &h.Tries, &h.CreatedAt, &h.UpdatedAt, &h.StartedAt, &h.ResetAt)
	return h, err
}

func getHelper(tx *sql.Tx, id string) (Helper, error) {
	h, err := scanHelper(tx.QueryRow(`SELECT `+helperCols+` FROM helpers WHERE id=?`, id))
	if err != nil {
		return h, fmt.Errorf("no such helper: %w", err)
	}
	return h, nil
}

// AskNew adds a question for a new helper, with the helper.
func (s *Store) AskNew(q Talk, helperID string) error {
	t := now()
	q.Via, q.Status = helperID, AskWaiting
	err := s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO helpers(id, item_id, status, created_at, updated_at, reset_at) VALUES (?,?,?,?,?,?)`, helperID, q.ItemID, HelpQueued, t, t, t); err != nil {
			return err
		}
		return insertTalk(tx, `INSERT`, q)
	})
	if err == nil {
		s.bumpTalk()
	}
	return err
}

// AskHelper adds a question for a helper already on its item.
func (s *Store) AskHelper(q Talk) error {
	q.Status = AskWaiting
	err := s.inTx(func(tx *sql.Tx) error {
		if err := insertTalk(tx, `INSERT`, q); err != nil {
			return err
		}
		return freshTries(tx, q.Via)
	})
	if err == nil {
		s.bumpTalk()
	}
	return err
}

// freshTries gives a helper a full set of tries, on every machine, because
// the human just asked. A failed one starts afresh: what was left of its
// last run is stopped.
func freshTries(tx *sql.Tx, id string) error {
	if _, err := tx.Exec(`UPDATE helpers SET tries=0, reset_at=?, updated_at=? WHERE id=?`, now(), now(), id); err != nil {
		return err
	}
	h, err := getHelper(tx, id)
	if err != nil || h.Status != HelpFailed {
		return err
	}
	return leaveRun(tx, h)
}

// GetHelper returns the helper, or ok=false.
func (s *Store) GetHelper(id string) (Helper, bool, error) {
	h, err := scanHelper(s.DB.QueryRow(`SELECT `+helperCols+` FROM helpers WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Helper{}, false, nil
	}
	return h, err == nil, err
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

// HelperWaits notes why a helper that has no run yet is waiting (status:
// HelpQueued or HelpAway).
func (s *Store) HelperWaits(id, status, why string) {
	s.changed(`UPDATE helpers SET status=?, error=?, updated_at=? WHERE id=? AND status IN ('queued','away')`, status, why, now(), id)
}

// ---- runs ---------------------------------------------------------------------

// Run states: a run is up (started, being started, or resumable) until
// docket decides to stop it, and stopped once its machine says it is.
const (
	RunUp      = "up"
	RunStop    = "stop"
	RunStopped = "stopped"
)

// Run is one session docket started for a helper.
type Run struct {
	Name, HelperID, Machine, SessionID, State string
	OnlyIdle                                  bool // stop it only if it's idle (its machine checks)
	CreatedAt                                 int64
	RaisedAt                                  int64 // when docket last tried to start or resume its session, unless that's over
	Raises                                    int   // how many times it has
	StopAt, TriedAt                           int64 // when docket decided to stop it, and last tried to
}

// A try at starting or resuming a session is over after this long (seconds),
// even if docket never heard how it went. Until then, a session that isn't
// there may still come up.
const raising = 5 * 60

// How a try at stopping a run went.
const (
	StopDone   = "done"   // it's stopped, or was already gone
	StopBusy   = "busy"   // it was to be stopped only if idle, and it isn't
	StopFailed = "failed" // docket can't tell: try again
)

func (s *Store) runs(where string, args ...any) []Run {
	rows, err := s.DB.Query(`SELECT name, helper_id, machine, session_id, state, only_idle, created_at, raised_at, raises, stop_at, tried_at FROM helper_runs `+where+` ORDER BY created_at, rowid`, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		var r Run
		if rows.Scan(&r.Name, &r.HelperID, &r.Machine, &r.SessionID, &r.State, &r.OnlyIdle, &r.CreatedAt, &r.RaisedAt, &r.Raises, &r.StopAt, &r.TriedAt) == nil {
			out = append(out, r)
		}
	}
	return out
}

// RunsToStop are the runs still to be stopped.
func (s *Store) RunsToStop() []Run { return s.runs(`WHERE state='stop'`) }

// HelperRuns are all of a helper's runs, oldest first.
func (s *Store) HelperRuns(helperID string) []Run { return s.runs(`WHERE helper_id=?`, helperID) }

// RunsOfSession are the helpers' runs a session has been.
func (s *Store) RunsOfSession(sessionID string) []Run {
	if sessionID == "" {
		return nil
	}
	return s.runs(`WHERE session_id=? AND helper_id LIKE 'help-%'`, sessionID)
}

// GetRun returns a run, or ok=false.
func (s *Store) GetRun(name string) (Run, bool) {
	rs := s.runs(`WHERE name=?`, name)
	if len(rs) == 0 {
		return Run{}, false
	}
	return rs[0], true
}

// StopRun asks for a run that's up to be stopped: only if it's idle when its
// machine looks, or whatever it's doing.
func (s *Store) StopRun(name string, onlyIdle bool) {
	s.changed(`UPDATE helper_runs SET state='stop', only_idle=?, stop_at=?, tried_at=0 WHERE name=? AND state='up'`, boolInt(onlyIdle), now(), name)
}

// RaiseRun records that docket is about to start or resume a run's session,
// so a stop isn't believed until that's over, and the run is up (again). It
// reports false for one its helper has moved on from, or that's to be
// stopped whatever it's doing, and for what isn't a run. (A laptop's isn't
// raised: it starts and stops what it's given, in order.)
func (s *Store) RaiseRun(name string) bool {
	ok := false
	err := s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE helper_runs SET state='up', raised_before=raised_at, raised_at=?, raises=raises+1 WHERE name=? AND (state<>'stop' OR only_idle=1)
			AND name=(SELECT run FROM helpers WHERE id=helper_id)`, now(), name)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		ok = n == 1
		return err
	})
	return ok && err == nil
}

// RaiseOver records that a try at starting or resuming a run's session is
// over for certain: it worked, or nothing came of it.
func (s *Store) RaiseOver(name string) {
	s.DB.Exec(`UPDATE helper_runs SET raised_at=raised_before, raised_before=0 WHERE name=?`, name)
}

// StopTried records how a try at stopping a run went. then is the run as it
// was just before it. One that was wanted again meanwhile stays up, and so
// does one that turned out to be busy. One that may have been coming up then,
// or has been raised since, isn't stopped yet, whatever was there when its
// machine looked: docket tries again.
func (s *Store) StopTried(then Run, how string) {
	switch {
	case how == StopDone && then.RaisedAt <= now()-raising:
		s.changed(`UPDATE helper_runs SET state=CASE WHEN raises=? THEN 'stopped' ELSE 'stop' END, tried_at=? WHERE name=? AND state='stop'`, then.Raises, now(), then.Name)
	case how == StopBusy:
		s.changed(`UPDATE helper_runs SET state='up', tried_at=? WHERE name=? AND state='stop' AND only_idle=1`, now(), then.Name)
	default:
		s.changed(`UPDATE helper_runs SET tried_at=? WHERE name=? AND state='stop'`, now(), then.Name)
	}
}

// StartRun claims a waiting helper for a new run, and gives that run the
// helper's waiting questions (they're in the message it starts with). ok is
// false when the helper or its questions have moved on.
func (s *Store) StartRun(id, machine, dir, place string) (h Helper, qs []Talk, ok bool, err error) {
	t := now()
	err = s.inTx(func(tx *sql.Tx) error {
		h, err = getHelper(tx, id)
		if err != nil || (h.Status != HelpQueued && h.Status != HelpAway) {
			return err
		}
		h.Runs++
		h.Tries++
		h.Run = fmt.Sprintf("%s-%d", id, h.Runs) // never an earlier run's name
		res, err := tx.Exec(`UPDATE talk SET status='sent', error='', run=?, delivery_id='', sent_at=?, got_at=0,
			had=CASE WHEN had='' THEN ' ' ELSE had END || ? || ' ' WHERE via=? AND who='you' AND status='waiting'`, h.Run, t, h.Run, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil // nothing to ask it
		}
		h.Status, h.Machine, h.Dir, h.Place, h.SessionID, h.Error, h.StartedAt, h.UpdatedAt = HelpStarting, machine, dir, place, "", "", t, t
		if _, err := tx.Exec(`UPDATE helpers SET status=?, machine=?, dir=?, place=?, run=?, session_id='', error='', runs=?, tries=?, started_at=?, updated_at=? WHERE id=?`,
			h.Status, machine, dir, place, h.Run, h.Runs, h.Tries, t, t, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO helper_runs(name, helper_id, machine, state, created_at) VALUES (?,?,?,'up',?)`, h.Run, id, machine, t); err != nil {
			return err
		}
		ok = true
		return nil
	})
	if err != nil || !ok {
		return h, nil, false, err
	}
	s.bumpTalk()
	qs, err = s.talk(`WHERE via=? AND run=? AND status='sent'`, id, h.Run)
	return h, qs, err == nil, err
}

// UndoRun takes back a run that certainly never started: its questions wait
// again. counted keeps it as one of the helper's tries.
func (s *Store) UndoRun(name string, counted bool) error {
	err := s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE helpers SET status='queued', run='', session_id='', error='', tries=MAX(tries-?,0), updated_at=? WHERE run=? AND status='starting'`, 1-boolInt(counted), now(), name)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil // it reported in after all, or docket moved on
		}
		if _, err := tx.Exec(`UPDATE talk SET status='waiting', run='', sent_at=0, had=CASE WHEN replace(had, ' ' || ? || ' ', ' ')=' ' THEN '' ELSE replace(had, ' ' || ? || ' ', ' ') END
			WHERE run=? AND who='you' AND status='sent'`, name, name, name); err != nil {
			return err
		}
		_, err = tx.Exec(`DELETE FROM helper_runs WHERE name=?`, name)
		return err
	})
	s.bumpTalk()
	return err
}

// RunSeen ties a session to the run it reports in as, the first time it
// does. Only a helper's current run counts, from the machine it was started
// on, and not one docket is already stopping. One docket had given up on
// (it took too long) takes its questions back.
func (s *Store) RunSeen(helperID, sessionID, machine, name string) error {
	if sessionID == "" || name == "" {
		return nil
	}
	h, ok, err := s.GetHelper(helperID)
	if err != nil || !ok || h.Run != name || h.SessionID != "" {
		return err // the usual case: nothing to write
	}
	err = s.inTx(func(tx *sql.Tx) error {
		t := now()
		res, err := tx.Exec(`UPDATE helper_runs SET session_id=? WHERE name=? AND helper_id=? AND machine=? AND state='up' AND session_id=''`, sessionID, name, helperID, machine)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		res, err = tx.Exec(`UPDATE helpers SET status='running', session_id=?, error='', updated_at=?
			WHERE id=? AND run=? AND session_id='' AND status IN ('starting','failed')`, sessionID, t, helperID, name)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		_, err = tx.Exec(`UPDATE talk SET got_at=?, error=CASE WHEN status='failed' THEN '' ELSE error END, status=CASE WHEN status='failed' THEN 'sent' ELSE status END
			WHERE run=? AND who='you' AND status IN ('sent','failed') AND delivery_id=''`, t, name)
		return err
	})
	s.bumpTalk()
	return err
}

// FollowUp sends a waiting question to a helper's running session, with the
// delivery that carries it (which resumes a session that has ended). A stop
// docket had planned for that run is called off. It reports whether it did:
// not if the question or the helper has moved on.
func (s *Store) FollowUp(q Talk, h Helper, d Delivery) bool {
	did := false
	d.TalkID = q.ID
	err := s.inTx(func(tx *sql.Tx) error {
		cur, err := getHelper(tx, h.ID)
		if err != nil || cur.Status != HelpRunning || cur.Run != h.Run {
			return err
		}
		res, err := tx.Exec(`UPDATE talk SET status='sent', error='', run=?, delivery_id=?, sent_at=? WHERE id=? AND who='you' AND status='waiting'`, h.Run, d.ID, now(), q.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		if err := insertDelivery(tx, d); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE starts SET status='expired', error='withdrawn: it was asked something' WHERE op='stop' AND name=? AND status='pending'`, h.Run); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE helper_runs SET state='up' WHERE name=?`, h.Run); err != nil {
			return err
		}
		did = true
		return nil
	})
	if err != nil || !did {
		return false
	}
	s.bumpTalk()
	return true
}

// leaveRun moves a helper on from its run, to wait for a new one. The run is
// to be stopped, whatever it's doing. A question certainly never sent to it
// waits for the next run. Any other it might have fails, since doing it
// twice could do harm: only the human asks it again. Nothing the old session
// says later makes one its own again, though its answer still counts.
func leaveRun(tx *sql.Tx, h Helper) error {
	for _, x := range []struct {
		q    string
		args []any
	}{
		{`UPDATE helper_runs SET stop_at=CASE WHEN state='stop' THEN stop_at ELSE ? END, state='stop', only_idle=0, tried_at=0 WHERE name=? AND state IN ('up','stop')`, []any{now(), h.Run}},
		// What failed earlier isn't this run's any more either.
		{`UPDATE talk SET delivery_id='' WHERE via=? AND who='you' AND status='failed'`, []any{h.ID}},
		{`UPDATE deliveries SET status='dropped', error='another session has it instead' WHERE status='pending' AND tried_at=0 AND attempts=0
			AND id IN (SELECT delivery_id FROM talk WHERE via=? AND who='you' AND status='sent' AND had='' AND delivery_id<>'')`, []any{h.ID}},
		{`UPDATE talk SET status='waiting', run='', delivery_id='', sent_at=0 WHERE via=? AND who='you' AND status='sent' AND had=''
			AND delivery_id IN (SELECT id FROM deliveries WHERE status='dropped' AND tried_at=0 AND attempts=0)`, []any{h.ID}},
		{`UPDATE deliveries SET status='dropped', error='docket has moved on from that session' WHERE status IN ('pending','sent')
			AND id IN (SELECT delivery_id FROM talk WHERE via=? AND who='you' AND status='sent' AND delivery_id<>'')`, []any{h.ID}},
		{`UPDATE talk SET status='failed', error='docket lost touch with the agent that has it', delivery_id='', seen_at=0 WHERE via=? AND who='you' AND status='sent' AND had<>''`, []any{h.ID}},
		{`UPDATE talk SET status='failed', error='docket can''t tell whether the last agent got it', delivery_id='', seen_at=0 WHERE via=? AND who='you' AND status='sent'`, []any{h.ID}},
		{`UPDATE helpers SET status='queued', run='', session_id='', error='', updated_at=? WHERE id=?`, []any{now(), h.ID}},
	} {
		if _, err := tx.Exec(x.q, x.args...); err != nil {
			return err
		}
	}
	return nil
}

// LeaveRun moves a helper on from its current run (see leaveRun), if that's
// still its run.
func (s *Store) LeaveRun(h Helper) error {
	err := s.inTx(func(tx *sql.Tx) error {
		cur, err := getHelper(tx, h.ID)
		if err != nil || cur.Run != h.Run || cur.Status != h.Status {
			return err
		}
		return leaveRun(tx, cur)
	})
	s.bumpTalk()
	return err
}

// FailHelper gives up on a helper, if it's still at the stage it was seen
// at, and on its unanswered questions. It keeps its run: if that session
// reports in after all, it carries on.
func (s *Store) FailHelper(h Helper, why string) bool {
	did := false
	err := s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE helpers SET status='failed', error=?, updated_at=? WHERE id=? AND status=? AND run=?`, why, now(), h.ID, h.Status, h.Run)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		did = true
		_, err = failQuestions(tx, why, `via=?`, h.ID)
		return err
	})
	if err != nil || !did {
		return false
	}
	s.bumpTalk()
	return true
}

// UnseenRuns are what's left of runs docket gave up on at least this long
// ago (seconds), whose session never reported in.
func (s *Store) UnseenRuns(after int64) []Run {
	return s.runs(`WHERE state='up' AND session_id='' AND name IN (SELECT run FROM helpers WHERE status='failed' AND updated_at < ?)`, now()-after)
}

// HelpTrustKey holds, for a helper's run that failed waiting on Claude's
// trust question, the folder Claude asked about.
const HelpTrustKey = "help:trust:"

// TrustBlocked is the folder a helper's current run waits to have trusted,
// or "": only while the helper failed on it and the run is still up and
// hasn't reported in.
func (s *Store) TrustBlocked(h Helper) string {
	if h.Status != HelpFailed || h.Run == "" || h.SessionID != "" {
		return ""
	}
	if r, ok := s.GetRun(h.Run); !ok || r.State != "up" || r.SessionID != "" {
		return ""
	}
	return s.Get(HelpTrustKey + h.Run)
}

// ResumeStart puts a helper that failed waiting on the trust question back
// to starting on the same run, with the questions that failed with it (h is
// the helper as it failed), once the question has been answered. It reports whether it did: not if the helper has moved
// on from that run.
func (s *Store) ResumeStart(h Helper) bool {
	did := false
	err := s.inTx(func(tx *sql.Tx) error {
		t := now()
		res, err := tx.Exec(`UPDATE helpers SET status='starting', error='', started_at=?, tries=0, reset_at=?, updated_at=?
			WHERE id=? AND status='failed' AND run=? AND session_id=''
			AND EXISTS (SELECT 1 FROM helper_runs WHERE name=? AND state='up' AND session_id='')`, t, t, t, h.ID, h.Run, h.Run)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		did = true
		// What failed with it: those it was started with wait for it as
		// before, and those asked since go to it once it's running.
		_, err = tx.Exec(`UPDATE talk SET status=CASE WHEN run=? AND delivery_id='' THEN 'sent' ELSE 'waiting' END, run=CASE WHEN run=? AND delivery_id='' THEN run ELSE '' END,
			error='', delivery_id='', seen_at=0 WHERE via=? AND who='you' AND status='failed' AND error=?`, h.Run, h.Run, h.ID, h.Error)
		return err
	})
	if err != nil || !did {
		return false
	}
	s.bumpTalk()
	return true
}

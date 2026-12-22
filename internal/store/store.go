// Package store is the server's SQLite database: raw events pulled from
// every machine, the sessions they describe, and the items in the queue.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS machines (
  name TEXT PRIMARY KEY,
  last_seen_at INTEGER,
  last_error TEXT,
  last_error_at INTEGER,
  failing_since INTEGER
);
CREATE TABLE IF NOT EXISTS cursors (
  machine TEXT PRIMARY KEY,
  cursor TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS events (
  id TEXT PRIMARY KEY,
  machine TEXT NOT NULL,
  ts TEXT,
  event TEXT,
  session_id TEXT,
  body TEXT NOT NULL,
  processed INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS events_todo ON events(processed, id);
CREATE INDEX IF NOT EXISTS events_todo_by_machine ON events(processed, machine, id);
CREATE INDEX IF NOT EXISTS events_by_machine ON events(machine, event, ts);
CREATE TABLE IF NOT EXISTS sessions (
  id TEXT PRIMARY KEY,
  machine TEXT,
  cwd TEXT,
  lead TEXT,
  name TEXT,
  tmux TEXT,
  bridge_id TEXT,
  pid INTEGER,
  state TEXT,
  waiting_for TEXT,
  transcript_path TEXT,
  started_at INTEGER,
  last_event_at INTEGER,
  ended_at INTEGER,
  pending_permission TEXT,
  last_message TEXT,
  has_plugin INTEGER NOT NULL DEFAULT 0,
  kind TEXT NOT NULL DEFAULT '',
  waiting_since INTEGER NOT NULL DEFAULT 0,
  nudges INTEGER NOT NULL DEFAULT 0,
  nudge_hits INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS sessions_by_machine ON sessions(machine, last_event_at);
CREATE TABLE IF NOT EXISTS items (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  status TEXT NOT NULL,
  title TEXT NOT NULL,
  body TEXT NOT NULL DEFAULT '',
  options TEXT NOT NULL DEFAULT '[]',
  recommend TEXT NOT NULL DEFAULT '',
  blocking INTEGER NOT NULL DEFAULT 0,
  blocks TEXT NOT NULL DEFAULT '',
  physical INTEGER NOT NULL DEFAULT 0,
  due TEXT NOT NULL DEFAULT '',
  dedupe_key TEXT,
  source TEXT NOT NULL DEFAULT '',
  machine TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  lead TEXT NOT NULL DEFAULT '',
  cwd TEXT NOT NULL DEFAULT '',
  quote TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL,
  mention_count INTEGER NOT NULL DEFAULT 1,
  snoozed_until INTEGER,
  resolved_at INTEGER,
  resolution TEXT NOT NULL DEFAULT '',
  answer TEXT NOT NULL DEFAULT '',
  answered_at INTEGER,
  pushed_at INTEGER,
  chief_note TEXT NOT NULL DEFAULT '',
  project TEXT NOT NULL DEFAULT '',
  component TEXT NOT NULL DEFAULT '',
  place TEXT NOT NULL DEFAULT '',
  urgency TEXT NOT NULL DEFAULT 'normal',
  urgent_since INTEGER NOT NULL DEFAULT 0,
  expires_at INTEGER NOT NULL DEFAULT 0,
  pinned TEXT NOT NULL DEFAULT '',
  stashed_at INTEGER NOT NULL DEFAULT 0,
  record TEXT NOT NULL DEFAULT '',
  next TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS items_active_dedupe ON items(dedupe_key)
  WHERE dedupe_key IS NOT NULL AND status IN ('maybe','open','snoozed','answered');
CREATE INDEX IF NOT EXISTS items_status ON items(status);
CREATE INDEX IF NOT EXISTS items_session ON items(session_id);
CREATE TABLE IF NOT EXISTS evidence (
  sha256 TEXT NOT NULL,
  item_id TEXT NOT NULL,
  name TEXT NOT NULL,
  mime TEXT NOT NULL DEFAULT '',
  size INTEGER NOT NULL DEFAULT 0,
  fetched INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (sha256, item_id)
);
CREATE TABLE IF NOT EXISTS deliveries (
  id TEXT PRIMARY KEY,
  item_id TEXT NOT NULL,
  machine TEXT NOT NULL,
  session_id TEXT NOT NULL,
  text TEXT NOT NULL,
  nonce TEXT NOT NULL,
  method TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  sent_at INTEGER,
  confirmed_at INTEGER,
  attempts INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT '',
  live_only INTEGER NOT NULL DEFAULT 0,
  quiet INTEGER NOT NULL DEFAULT 0,
  question TEXT NOT NULL DEFAULT '',
  answered_at INTEGER NOT NULL DEFAULT 0,
  talk_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS deliveries_status ON deliveries(status);
CREATE TABLE IF NOT EXISTS decisions (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  item_id TEXT NOT NULL,
  ts INTEGER NOT NULL,
  action TEXT NOT NULL,
  answer TEXT NOT NULL DEFAULT '',
  prev_status TEXT NOT NULL DEFAULT '',
  context TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS jobs (
  scope TEXT NOT NULL,
  name TEXT NOT NULL,
  machine TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  lead TEXT NOT NULL DEFAULT '',
  every INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL,
  note TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL,
  last_beat_at INTEGER NOT NULL,
  ended_at INTEGER,
  notified TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (scope, name)
);
CREATE TABLE IF NOT EXISTS quota (
  machine TEXT NOT NULL,
  account TEXT NOT NULL DEFAULT '',
  win TEXT NOT NULL,
  used_pct REAL NOT NULL,
  resets_at INTEGER NOT NULL DEFAULT 0,
  captured_at INTEGER NOT NULL,
  PRIMARY KEY (machine, win)
);
CREATE TABLE IF NOT EXISTS usage (
  machine TEXT NOT NULL,
  session_id TEXT NOT NULL,
  day TEXT NOT NULL,
  cwd TEXT NOT NULL DEFAULT '',
  input INTEGER NOT NULL DEFAULT 0,
  output INTEGER NOT NULL DEFAULT 0,
  cache_write INTEGER NOT NULL DEFAULT 0,
  cache_read INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (machine, session_id, day)
);
CREATE TABLE IF NOT EXISTS rules (
  id TEXT PRIMARY KEY,
  text TEXT NOT NULL,
  scope TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  evidence TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS projects (
  name TEXT PRIMARY KEY,
  description TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  archived INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS project_dirs (
  machine TEXT NOT NULL,
  dir TEXT NOT NULL,
  project TEXT NOT NULL,
  updated_at INTEGER NOT NULL,
  votes INTEGER NOT NULL DEFAULT 1,
  PRIMARY KEY (machine, dir)
);
CREATE TABLE IF NOT EXISTS item_aliases (
  alias TEXT PRIMARY KEY,
  item_id TEXT NOT NULL,
  machine TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL DEFAULT 0,
  session_id TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS kv (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS dictations (
  id TEXT PRIMARY KEY,
  login TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT 'text',
  status TEXT NOT NULL,
  audio_sha TEXT NOT NULL DEFAULT '',
  audio_ms INTEGER NOT NULL DEFAULT 0,
  next_seq INTEGER NOT NULL DEFAULT 0,
  transcript TEXT NOT NULL DEFAULT '',
  text TEXT NOT NULL DEFAULT '',
  project_hint TEXT NOT NULL DEFAULT '',
  auto_send INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT '',
  attempts INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  sent_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS dictations_status ON dictations(status);
CREATE TABLE IF NOT EXISTS ideas (
  id TEXT PRIMARY KEY,
  dictation_id TEXT NOT NULL DEFAULT '',
  project TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL,
  body TEXT NOT NULL DEFAULT '',
  route TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  machine TEXT NOT NULL DEFAULT '',
  dir TEXT NOT NULL DEFAULT '',
  place TEXT NOT NULL DEFAULT '',
  session_name TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  item_id TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  attempts INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  started_at INTEGER NOT NULL DEFAULT 0,
  ended_at INTEGER NOT NULL DEFAULT 0,
  stopped_at INTEGER NOT NULL DEFAULT 0,
  reset_at INTEGER NOT NULL DEFAULT 0,
  want TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS ideas_status ON ideas(status);
CREATE INDEX IF NOT EXISTS ideas_item ON ideas(item_id);
CREATE INDEX IF NOT EXISTS ideas_session ON ideas(session_id);
CREATE TABLE IF NOT EXISTS starts (
  id TEXT PRIMARY KEY,
  machine TEXT NOT NULL,
  op TEXT NOT NULL DEFAULT 'start',
  name TEXT NOT NULL,
  cwd TEXT NOT NULL DEFAULT '',
  idea_id TEXT NOT NULL DEFAULT '',
  prompt TEXT NOT NULL DEFAULT '',
  args TEXT NOT NULL DEFAULT '[]',
  status TEXT NOT NULL,
  error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  sent_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS starts_status ON starts(machine, status);
`

// ftsSchema is the search index over items (made after migrate, which adds
// the columns it reads). ftsColumns are the columns it indexes; ensureFTS
// rebuilds an index that lacks the last of them.
const ftsColumns = `title, body, quote, answer, resolution, next, agent_note`

var ftsSchema = `
CREATE VIRTUAL TABLE IF NOT EXISTS items_fts USING fts5(id UNINDEXED, ` + ftsColumns + `, tokenize='porter unicode61');
CREATE TRIGGER IF NOT EXISTS items_fts_ai AFTER INSERT ON items BEGIN
  INSERT INTO items_fts(id, ` + ftsColumns + `) VALUES (new.id, ` + newCols + `);
END;
CREATE TRIGGER IF NOT EXISTS items_fts_au AFTER UPDATE OF ` + ftsColumns + ` ON items BEGIN
  DELETE FROM items_fts WHERE id = old.id;
  INSERT INTO items_fts(id, ` + ftsColumns + `) VALUES (new.id, ` + newCols + `);
END;
CREATE TRIGGER IF NOT EXISTS items_fts_ad AFTER DELETE ON items BEGIN
  DELETE FROM items_fts WHERE id = old.id;
END;
`

var newCols = "new." + strings.ReplaceAll(ftsColumns, ", ", ", new.")

// ensureFTS makes the search index, or rebuilds one an older docket made
// with fewer columns (it didn't search a progress entry's next step), and
// fills it from the items.
func ensureFTS(db *sql.DB) error {
	has := func(q interface {
		QueryRow(string, ...any) *sql.Row
	}) (exists, current bool) {
		var n, cur int
		q.QueryRow(`SELECT COUNT(*), COALESCE(SUM(name='agent_note'),0) FROM pragma_table_info('items_fts')`).Scan(&n, &cur)
		return n > 0, cur > 0
	}
	if exists, current := has(db); exists && current {
		_, err := db.Exec(ftsSchema) // the triggers, if a crash left them out
		return err
	}
	// One transaction, checked again inside it: another docket process
	// opening the same database may be doing this too.
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	exists, current := has(tx)
	if exists && current {
		return nil
	}
	if exists {
		for _, q := range []string{`DROP TRIGGER IF EXISTS items_fts_ai`, `DROP TRIGGER IF EXISTS items_fts_au`, `DROP TRIGGER IF EXISTS items_fts_ad`, `DROP TABLE items_fts`} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ftsSchema); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO items_fts(id, ` + ftsColumns + `) SELECT id, ` + ftsColumns + ` FROM items`); err != nil {
		return err
	}
	return tx.Commit()
}

// Active statuses: the item still needs someone.
var Active = []string{"maybe", "open", "snoozed", "answered"}

type Store struct {
	DB   *sql.DB
	path string
	// logged, when set (Logging), collects the ids of the decisions this
	// handle logs.
	logged *[]int64
}

// Logging is a handle on the same database that appends the id of every
// decision it logs to sink, so a caller learns which decision its own call
// made (another request may log one on the same item at the same moment).
func (s *Store) Logging(sink *[]int64) *Store {
	return &Store{DB: s.DB, path: s.path, logged: sink}
}

// LastLogged is the id of the last decision this handle logged (0: none).
func (s *Store) LastLogged() int64 {
	if s.logged == nil || len(*s.logged) == 0 {
		return 0
	}
	return (*s.logged)[len(*s.logged)-1]
}

// logDecision runs the INSERT INTO decisions q and notes the new row's id
// for Logging.
func (s *Store) logDecision(tx *sql.Tx, q string, args ...any) error {
	res, err := tx.Exec(q, args...)
	if err != nil {
		return err
	}
	if s.logged != nil {
		if id, err := res.LastInsertId(); err == nil {
			*s.logged = append(*s.logged, id)
		}
	}
	return nil
}

// Path is the database file.
func (s *Store) Path() string { return s.path }

// Open opens (creating if needed) the database at path.
func Open(path string) (*Store, error) {
	// (The path is in a URI: what a URI would read otherwise is escaped.)
	uri := "file:" + strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
	db, err := sql.Open("sqlite", uri+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite: one writer; keeps transactions simple
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: schema: %w", err)
	}
	if _, err := db.Exec(emailSchema + draftSchema + talkSchema + buildsSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: email schema: %w", err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: migrate: %w", err)
	}
	if err := upgradeTalk(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: talk: %w", err)
	}
	if err := upgradeBuilds(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: builds: %w", err)
	}
	// Every stored message takes MAX(seq)+1, and every draft reads MAX(seq):
	// without an index each is a scan of all mail. (Made here, not in the
	// schema: an older database only has the column once migrate adds it.)
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS email_messages_seq ON email_messages(seq)`); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: seq index: %w", err)
	}
	db.Exec(`UPDATE email_messages SET seq=rowid WHERE seq=0`)                                               // messages from before seq existed
	db.Exec(`UPDATE email_drafts SET basis=(SELECT COALESCE(MAX(seq),0) FROM email_messages) WHERE basis=0`) // drafts from before basis existed
	if err := ensureFTS(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: search index: %w", err)
	}
	upgradeItems(db)
	return &Store{DB: db, path: path}, nil
}

// upgradeItems runs once on a database from before agents became the only
// filers: it closes what the old version guessed from chat text or raised
// for every permission prompt, and per-session login failures (now one per
// machine). Best effort: a failure leaves them for the human to dismiss.
func upgradeItems(db *sql.DB) {
	var done string
	db.QueryRow(`SELECT v FROM kv WHERE k='upgrade:agents-file'`).Scan(&done)
	if done != "" {
		return
	}
	t := now()
	db.Exec(`UPDATE items SET status='dismissed', resolution='closed by the upgrade: guessed from chat or raised by a hook', resolved_at=?, updated_at=?
		WHERE status IN ('maybe','open','snoozed') AND (status='maybe' OR source IN ('backfill','notification','permission_denied')
		OR ((dedupe_key LIKE 'stopfail:%' OR dedupe_key LIKE 'auth:%') AND session_id<>''))`, t, t)
	// Folder mappings from before voting were explicit choices: give them weight.
	db.Exec(`UPDATE project_dirs SET votes=3 WHERE votes<3`)
	db.Exec(`INSERT OR REPLACE INTO kv(k, v) VALUES ('upgrade:agents-file', ?)`, fmt.Sprint(t))
}

// columns added after a table was first created; migrate adds any that an
// older database lacks.
var added = []struct{ table, column, ddl string }{
	{"sessions", "kind", "TEXT NOT NULL DEFAULT ''"},
	{"sessions", "waiting_since", "INTEGER NOT NULL DEFAULT 0"},
	{"decisions", "context", "TEXT NOT NULL DEFAULT ''"},
	{"items", "chief_note", "TEXT NOT NULL DEFAULT ''"},
	{"items", "project", "TEXT NOT NULL DEFAULT ''"},
	{"items", "component", "TEXT NOT NULL DEFAULT ''"},
	{"items", "place", "TEXT NOT NULL DEFAULT ''"},
	{"items", "urgency", "TEXT NOT NULL DEFAULT 'normal'"},
	{"items", "urgent_since", "INTEGER NOT NULL DEFAULT 0"},
	{"items", "expires_at", "INTEGER NOT NULL DEFAULT 0"},
	{"items", "pinned", "TEXT NOT NULL DEFAULT ''"},
	{"items", "stashed_at", "INTEGER NOT NULL DEFAULT 0"},
	{"deliveries", "live_only", "INTEGER NOT NULL DEFAULT 0"},
	{"deliveries", "quiet", "INTEGER NOT NULL DEFAULT 0"},
	{"deliveries", "kind", "TEXT NOT NULL DEFAULT ''"},
	{"deliveries", "hold_until", "INTEGER NOT NULL DEFAULT 0"},
	{"item_aliases", "machine", "TEXT NOT NULL DEFAULT ''"},
	{"item_aliases", "created_at", "INTEGER NOT NULL DEFAULT 0"},
	{"item_aliases", "session_id", "TEXT NOT NULL DEFAULT ''"},
	{"project_dirs", "votes", "INTEGER NOT NULL DEFAULT 1"},
	{"project_dirs", "remote", "TEXT NOT NULL DEFAULT ''"},
	{"project_dirs", "clone", "INTEGER NOT NULL DEFAULT 0"},
	{"sessions", "idea", "TEXT NOT NULL DEFAULT ''"},
	{"sessions", "agent", "TEXT NOT NULL DEFAULT ''"},
	{"ideas", "reset_at", "INTEGER NOT NULL DEFAULT 0"},
	{"email_threads", "idea_id", "TEXT NOT NULL DEFAULT ''"},
	{"email_threads", "idea_status", "TEXT NOT NULL DEFAULT ''"},
	{"email_threads", "triage_fails", "INTEGER NOT NULL DEFAULT 0"},
	{"email_outbox", "answers", "TEXT NOT NULL DEFAULT ''"},
	{"email_drafts", "basis", "INTEGER NOT NULL DEFAULT 0"},
	{"email_messages", "seq", "INTEGER NOT NULL DEFAULT 0"},
	{"email_drafts", "hand_recipients", "INTEGER NOT NULL DEFAULT 0"},
	{"items", "record", "TEXT NOT NULL DEFAULT ''"},
	{"items", "next", "TEXT NOT NULL DEFAULT ''"},
	{"deliveries", "question", "TEXT NOT NULL DEFAULT ''"},
	{"dictations", "ask_item", "TEXT NOT NULL DEFAULT ''"},
	{"dictations", "ask_to", "TEXT NOT NULL DEFAULT ''"},
	{"deliveries", "answered_at", "INTEGER NOT NULL DEFAULT 0"},
	{"deliveries", "tried_at", "INTEGER NOT NULL DEFAULT 0"},
	{"deliveries", "refused", "INTEGER NOT NULL DEFAULT 0"},
	{"deliveries", "talk_id", "TEXT NOT NULL DEFAULT ''"},
	{"sessions", "run", "TEXT NOT NULL DEFAULT ''"},
	{"ideas", "want", "TEXT NOT NULL DEFAULT ''"},
	{"ideas", "blocked", "TEXT NOT NULL DEFAULT ''"},
	{"deliveries", "from_machine", "TEXT NOT NULL DEFAULT ''"},
	{"deliveries", "from_session", "TEXT NOT NULL DEFAULT ''"},
	{"sessions", "limit_hit_at", "INTEGER NOT NULL DEFAULT 0"},
	{"sessions", "limit_resets_at", "INTEGER NOT NULL DEFAULT 0"},
	{"sessions", "limit_kind", "TEXT NOT NULL DEFAULT ''"},
	{"sessions", "limit_nudges", "INTEGER NOT NULL DEFAULT 0"},
	{"sessions", "limit_nudged_at", "INTEGER NOT NULL DEFAULT 0"},
	{"deliveries", "limit_hit_at", "INTEGER NOT NULL DEFAULT 0"},
	{"deliveries", "withdrawn_by", "INTEGER NOT NULL DEFAULT 0"},
	{"items", "agent_note", "TEXT NOT NULL DEFAULT ''"},
	{"items", "agent_closed_at", "INTEGER NOT NULL DEFAULT 0"},
	{"deliveries", "ack_due", "INTEGER NOT NULL DEFAULT 0"},
	{"starts", "ack_due", "INTEGER NOT NULL DEFAULT 0"},
	{"starts", "hands", "INTEGER NOT NULL DEFAULT 0"},
}

func migrate(db *sql.DB) error {
	for _, a := range added {
		rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, a.table)
		if err != nil {
			return err
		}
		have := false
		for rows.Next() {
			var n string
			rows.Scan(&n)
			if n == a.column {
				have = true
			}
		}
		rows.Close()
		if !have {
			// Another docket process (a laptop's `server receive` next to
			// `serve`) may add the same column at the same moment.
			if _, err := db.Exec(`ALTER TABLE ` + a.table + ` ADD COLUMN ` + a.column + ` ` + a.ddl); err != nil && !strings.Contains(err.Error(), "duplicate column") {
				return fmt.Errorf("add %s.%s: %w", a.table, a.column, err)
			}
		}
	}
	return nil
}

// AnyFiled reports whether an agent on any machine has ever filed an item.
func (s *Store) AnyFiled() bool {
	var any bool
	s.DB.QueryRow(`SELECT EXISTS (SELECT 1 FROM items WHERE source='cli')`).Scan(&any)
	return any
}

// Search finds items (open or closed) matching every word of q, best first.
func (s *Store) Search(q string, limit int) ([]Item, error) {
	var terms []string
	for _, w := range strings.Fields(q) {
		w = strings.Map(func(r rune) rune {
			if r == '"' || r == '*' || r == '(' || r == ')' || r == ':' || r == '^' {
				return -1
			}
			return r
		}, w)
		if w != "" {
			terms = append(terms, `"`+w+`"*`)
		}
	}
	if len(terms) == 0 {
		return nil, nil
	}
	rows, err := s.DB.Query(`SELECT `+prefixed("i.", itemCols)+` FROM items_fts f JOIN items i ON i.id = f.id WHERE items_fts MATCH ? ORDER BY bm25(items_fts, 0, 8, 2, 2, 4, 1, 2, 1) LIMIT ?`, strings.Join(terms, " "), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// prefixed qualifies a column list (handling COALESCE(...) wrappers).
func prefixed(p, cols string) string {
	var out []string
	for _, c := range strings.Split(cols, ", ") {
		c = strings.TrimSpace(c)
		if strings.HasPrefix(c, "COALESCE(") {
			out = append(out, "COALESCE("+p+strings.TrimPrefix(c, "COALESCE("))
		} else {
			out = append(out, p+c)
		}
	}
	return strings.Join(out, ", ")
}

// EvidenceRow is evidence with the item it belongs to.
type EvidenceRow struct {
	Evidence
	ItemTitle  string
	ItemStatus string
	ItemKind   string
	Machine    string
	CreatedAt  int64
}

// AllEvidence lists evidence across items, newest first, optionally
// filtered by words in the file name or item title.
func (s *Store) AllEvidence(q string, limit int) ([]EvidenceRow, error) {
	query := `SELECT e.sha256, e.item_id, e.name, e.mime, e.size, e.fetched, i.title, i.status, i.kind, i.machine, i.created_at
		FROM evidence e JOIN items i ON i.id = e.item_id`
	var args []any
	for _, w := range strings.Fields(q) {
		if len(args) == 0 {
			query += ` WHERE`
		} else {
			query += ` AND`
		}
		query += ` (e.name LIKE ? OR i.title LIKE ?)`
		args = append(args, "%"+w+"%", "%"+w+"%")
	}
	query += ` ORDER BY i.created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.DB.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EvidenceRow
	for rows.Next() {
		var r EvidenceRow
		var f int
		if err := rows.Scan(&r.SHA256, &r.ItemID, &r.Name, &r.Mime, &r.Size, &f, &r.ItemTitle, &r.ItemStatus, &r.ItemKind, &r.Machine, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Fetched, r.Gone = f > 0, f < 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) Close() error { return s.DB.Close() }

func now() int64 { return time.Now().Unix() }

// ---- ingest ---------------------------------------------------------------

// Cursor returns the stored spool cursor for a machine ("" = start).
func (s *Store) Cursor(machine string) (string, error) {
	var c string
	err := s.DB.QueryRow(`SELECT cursor FROM cursors WHERE machine=?`, machine).Scan(&c)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return c, err
}

// RawEvent is one spool record as received.
type RawEvent struct {
	ID        string
	Machine   string
	TS        string
	Event     string
	SessionID string
	Body      []byte
}

// IngestBatch stores records and the new cursor in one transaction, so a
// crash can neither lose nor duplicate records. It returns how many were new.
func (s *Store) IngestBatch(machine string, evs []RawEvent, cursor string) (int, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	ins, err := tx.Prepare(`INSERT OR IGNORE INTO events(id, machine, ts, event, session_id, body) VALUES (?,?,?,?,?,?)`)
	if err != nil {
		return 0, err
	}
	defer ins.Close()
	n := 0
	for _, e := range evs {
		res, err := ins.Exec(e.ID, machine, e.TS, e.Event, e.SessionID, string(e.Body))
		if err != nil {
			return 0, err
		}
		if k, _ := res.RowsAffected(); k > 0 {
			n++
		}
	}
	if cursor != "" {
		if _, err := tx.Exec(`INSERT INTO cursors(machine, cursor) VALUES (?,?) ON CONFLICT(machine) DO UPDATE SET cursor=excluded.cursor`, machine, cursor); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(`INSERT INTO machines(name, last_seen_at, failing_since) VALUES (?,?,NULL)
		ON CONFLICT(name) DO UPDATE SET last_seen_at=excluded.last_seen_at, failing_since=NULL`, machine, now()); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// MachineError records a failed pull or push for a machine.
func (s *Store) MachineError(machine, msg string) error {
	t := now()
	_, err := s.DB.Exec(`INSERT INTO machines(name, last_error, last_error_at, failing_since) VALUES (?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET last_error=excluded.last_error, last_error_at=excluded.last_error_at,
		failing_since=COALESCE(machines.failing_since, excluded.failing_since)`, machine, msg, t, t)
	return err
}

// MachineSeen records a successful contact with a machine.
func (s *Store) MachineSeen(machine string) error {
	_, err := s.DB.Exec(`INSERT INTO machines(name, last_seen_at) VALUES (?,?)
		ON CONFLICT(name) DO UPDATE SET last_seen_at=excluded.last_seen_at, failing_since=NULL`, machine, now())
	return err
}

type Machine struct {
	Name         string
	LastSeenAt   int64
	LastError    string
	LastErrorAt  int64
	FailingSince int64
}

func (s *Store) Machines() ([]Machine, error) {
	rows, err := s.DB.Query(`SELECT name, COALESCE(last_seen_at,0), COALESCE(last_error,''), COALESCE(last_error_at,0), COALESCE(failing_since,0) FROM machines ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Machine
	for rows.Next() {
		var m Machine
		if err := rows.Scan(&m.Name, &m.LastSeenAt, &m.LastError, &m.LastErrorAt, &m.FailingSince); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Unprocessed returns events not yet turned into items, oldest first.
//
// With machines named, those in first go before those in later (shared
// machines, so that one sending a flood, or ids that sort first, waits
// behind the others), and any other machine's after both. Within each group
// events go in id order: the order they happened, across machines too.
func (s *Store) Unprocessed(limit int, groups ...[]string) ([]RawEvent, error) {
	for _, g := range groups {
		var out []RawEvent
		for _, m := range g {
			evs, err := s.unprocessed(`WHERE processed=0 AND machine=? ORDER BY id LIMIT ?`, m, limit)
			if err != nil {
				return nil, err
			}
			out = append(out, evs...)
		}
		if len(out) > 0 {
			sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
			return out[:min(limit, len(out))], nil
		}
	}
	return s.unprocessed(`WHERE processed=0 ORDER BY id LIMIT ?`, limit)
}

func (s *Store) unprocessed(where string, args ...any) ([]RawEvent, error) {
	rows, err := s.DB.Query(`SELECT id, machine, COALESCE(ts,''), COALESCE(event,''), COALESCE(session_id,''), body FROM events `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RawEvent
	for rows.Next() {
		var e RawEvent
		var body string
		if err := rows.Scan(&e.ID, &e.Machine, &e.TS, &e.Event, &e.SessionID, &body); err != nil {
			return nil, err
		}
		e.Body = []byte(body)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) MarkProcessed(id string) error {
	_, err := s.DB.Exec(`UPDATE events SET processed=1 WHERE id=?`, id)
	return err
}

// ---- sessions -------------------------------------------------------------

type Session struct {
	ID                string
	Machine           string
	Cwd               string
	Lead              string
	Name              string
	Tmux              string
	BridgeID          string
	PID               int64
	State             string // busy | idle | waiting | ended
	WaitingFor        string
	TranscriptPath    string
	StartedAt         int64
	LastEventAt       int64
	EndedAt           int64
	PendingPermission string
	LastMessage       string
	HasPlugin         bool
	Kind              string // interactive | bg | … (from the session registry)
	WaitingSince      int64
	Idea              string // the idea docket started it for (DOCKET_IDEA), or the helper (DOCKET_HELP)
	Run               string // the name docket started it under (DOCKET_RUN): it outlasts the session's id
	Agent             string // its agent CLI: "" (Claude Code), "codex" or "opencode"
	// A usage limit stopped its last turn at LimitHitAt (0: none since its
	// last turn that finished), resetting at LimitResetsAt (0: unknown).
	// LimitNudges counts docket's nudges to carry on since its last turn
	// that finished; LimitNudgedAt is the latest, or when the session was
	// resumed if that's later (its next nudge waits from there).
	LimitHitAt, LimitResetsAt int64
	LimitKind                 string
	LimitNudges               int64
	LimitNudgedAt             int64
}

const sessionCols = `id, COALESCE(machine,''), COALESCE(cwd,''), COALESCE(lead,''), COALESCE(name,''), COALESCE(tmux,''), COALESCE(bridge_id,''), COALESCE(pid,0), COALESCE(state,''), COALESCE(waiting_for,''), COALESCE(transcript_path,''), COALESCE(started_at,0), COALESCE(last_event_at,0), COALESCE(ended_at,0), COALESCE(pending_permission,''), COALESCE(last_message,''), has_plugin, kind, waiting_since, idea, run, agent, limit_hit_at, limit_resets_at, limit_kind, limit_nudges, limit_nudged_at`

func scanSession(sc interface{ Scan(...any) error }) (Session, error) {
	var x Session
	var plugin int
	err := sc.Scan(&x.ID, &x.Machine, &x.Cwd, &x.Lead, &x.Name, &x.Tmux, &x.BridgeID, &x.PID, &x.State, &x.WaitingFor, &x.TranscriptPath, &x.StartedAt, &x.LastEventAt, &x.EndedAt, &x.PendingPermission, &x.LastMessage, &plugin, &x.Kind, &x.WaitingSince, &x.Idea, &x.Run, &x.Agent, &x.LimitHitAt, &x.LimitResetsAt, &x.LimitKind, &x.LimitNudges, &x.LimitNudgedAt)
	if x.Agent == "claude" {
		x.Agent = ""
	}
	x.HasPlugin = plugin != 0
	return x, err
}

// sessionIDRe is what a session id may look like: Claude Code's are UUIDs.
// Anything else (control characters, spaces, a megabyte) is refused.
var sessionIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// SessionIDOK reports a well-formed session id.
func SessionIDOK(id string) bool { return sessionIDRe.MatchString(id) }

// UnprocessedOn counts a machine's records still to process.
func (s *Store) UnprocessedOn(machine string) int {
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE processed=0 AND machine=?`, machine).Scan(&n)
	return n
}

// MakeRoomForSession keeps a machine to at most max running sessions (one
// more coming), taking its least recently active ones for ended, and to a
// bounded history: its oldest ended sessions past 4*max are forgotten.
func (s *Store) MakeRoomForSession(machine string, max int) {
	var n, all int
	s.DB.QueryRow(`SELECT COUNT(*), COALESCE(SUM(COALESCE(state,'') != 'ended'),0) FROM sessions WHERE machine=?`, machine).Scan(&all, &n)
	if n >= max {
		s.DB.Exec(`UPDATE sessions SET state='ended', ended_at=? WHERE id IN (
			SELECT id FROM sessions WHERE machine=? AND COALESCE(state,'') != 'ended' ORDER BY COALESCE(last_event_at,0) LIMIT ?)`, now(), machine, n-max+1)
	}
	if all >= 5*max {
		s.PruneSessions(machine, 4*max)
	}
}

// PruneSessions forgets a machine's oldest ended sessions past keep.
func (s *Store) PruneSessions(machine string, keep int) {
	s.DB.Exec(`DELETE FROM sessions WHERE id IN (
		SELECT id FROM sessions WHERE machine=? AND state='ended' ORDER BY COALESCE(last_event_at,0) DESC LIMIT -1 OFFSET ?)`, machine, keep)
}

// SessionMachine is the machine docket knows a session on ("" if none yet).
func (s *Store) SessionMachine(id string) string {
	var m string
	s.DB.QueryRow(`SELECT COALESCE(machine,'') FROM sessions WHERE id=?`, id).Scan(&m)
	return m
}

// GetSession returns the session, or ok=false.
func (s *Store) GetSession(id string) (Session, bool, error) {
	x, err := scanSession(s.DB.QueryRow(`SELECT `+sessionCols+` FROM sessions WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, false, nil
	}
	return x, err == nil, err
}

// SessionPatch updates only the fields that are set.
type SessionPatch struct {
	Machine, Cwd, Lead, Name, Tmux, BridgeID, State, WaitingFor, TranscriptPath, PendingPermission, LastMessage, Kind, Idea, Run, Agent, LimitKind *string
	PID, StartedAt, LastEventAt, EndedAt, WaitingSince, LimitHitAt, LimitResetsAt, LimitNudges, LimitNudgedAt                                      *int64
	HasPlugin                                                                                                                                      *bool
}

func Str(s string) *string { return &s }
func Int(i int64) *int64   { return &i }
func Bool(b bool) *bool    { return &b }

// PatchSession creates the session if needed and applies the patch.
func (s *Store) PatchSession(id string, p SessionPatch) error {
	if id == "" {
		return nil
	}
	if _, err := s.DB.Exec(`INSERT OR IGNORE INTO sessions(id) VALUES (?)`, id); err != nil {
		return err
	}
	var sets []string
	var args []any
	add := func(col string, v any) { sets = append(sets, col+"=?"); args = append(args, v) }
	for col, v := range map[string]*string{"machine": p.Machine, "cwd": p.Cwd, "lead": p.Lead, "name": p.Name, "tmux": p.Tmux, "bridge_id": p.BridgeID, "state": p.State, "waiting_for": p.WaitingFor, "transcript_path": p.TranscriptPath, "pending_permission": p.PendingPermission, "last_message": p.LastMessage, "kind": p.Kind, "idea": p.Idea, "run": p.Run, "agent": p.Agent, "limit_kind": p.LimitKind} {
		if v != nil {
			add(col, *v)
		}
	}
	for col, v := range map[string]*int64{"pid": p.PID, "started_at": p.StartedAt, "last_event_at": p.LastEventAt, "ended_at": p.EndedAt, "waiting_since": p.WaitingSince, "limit_hit_at": p.LimitHitAt, "limit_resets_at": p.LimitResetsAt, "limit_nudges": p.LimitNudges, "limit_nudged_at": p.LimitNudgedAt} {
		if v != nil {
			add(col, *v)
		}
	}
	if p.HasPlugin != nil {
		add("has_plugin", boolInt(*p.HasPlugin))
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, id)
	_, err := s.DB.Exec(`UPDATE sessions SET `+strings.Join(sets, ", ")+` WHERE id=?`, args...)
	return err
}

// LimitedSessions lists the running sessions a usage limit stopped that
// haven't carried on since.
func (s *Store) LimitedSessions() ([]Session, error) {
	rows, err := s.DB.Query(`SELECT ` + sessionCols + ` FROM sessions WHERE limit_hit_at > 0 AND COALESCE(state,'') != 'ended' ORDER BY limit_hit_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		x, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Sessions lists sessions, most recently active first.
func (s *Store) Sessions(includeEnded bool, limit int) ([]Session, error) {
	return s.SessionsOn("", includeEnded, limit)
}

// SessionsOn is Sessions on one machine ("" for every machine), so one
// machine with many sessions can't push another's out of the list.
func (s *Store) SessionsOn(machine string, includeEnded bool, limit int) ([]Session, error) {
	q := `SELECT ` + sessionCols + ` FROM sessions WHERE (?='' OR machine=?)`
	if !includeEnded {
		q += ` AND COALESCE(state,'') != 'ended'`
	}
	q += ` ORDER BY COALESCE(last_event_at,0) DESC LIMIT ?`
	rows, err := s.DB.Query(q, machine, machine, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		x, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// ---- items ----------------------------------------------------------------

// Progress entries: a sentence or two an agent posts when it finishes a major
// stage. They're kept as items so search, the sheet and Ask the agent work on
// them, but with their own status, so nothing that gathers what needs the
// human (the docket, its badge, pushes, expiry, the agents' context) sees them.
const (
	KindProgress = "progress"
	StatusLogged = "logged"
)

type Item struct {
	ID           string
	Kind         string
	Status       string
	Title        string
	Body         string
	Options      []string
	Recommend    string
	Blocking     bool
	Blocks       string
	Physical     bool
	Due          string
	DedupeKey    string
	Source       string
	Machine      string
	SessionID    string
	Lead         string
	Cwd          string
	Quote        string
	CreatedAt    int64
	UpdatedAt    int64
	LastSeenAt   int64
	MentionCount int
	SnoozedUntil int64
	ResolvedAt   int64
	Resolution   string
	Answer       string
	AnsweredAt   int64
	PushedAt     int64
	ChiefNote    string
	Project      string
	Component    string
	Place        string
	Urgency      string // now | soon | normal
	UrgentSince  int64  // when urgency last became "now"
	ExpiresAt    int64  // the item closes on its own after this (0: never)
	Pinned       string // comma-separated fields the human set by hand
	StashedAt    int64  // when the human put it on their Stash (0: never)
	Record       string // where the full version lives in the project (a path or URL), as the agent said
	Next         string // a progress entry: what the agent is starting next
	AgentNote    string // the agent's closing note, sent after the human had closed it
	// AgentClosedAt is when the agent closed it too, after the human had
	// (with or without a note): undoing the human's close leaves it closed
	// by the agent.
	AgentClosedAt int64

	// Ongoing marks an upsert that re-checks a standing condition (a session
	// still waiting, a machine still down). It refreshes the item without
	// counting another mention. Not stored.
	Ongoing bool
}

const itemCols = `id, kind, status, title, body, options, recommend, blocking, blocks, physical, due, COALESCE(dedupe_key,''), source, machine, session_id, lead, cwd, quote, created_at, updated_at, last_seen_at, mention_count, COALESCE(snoozed_until,0), COALESCE(resolved_at,0), resolution, answer, COALESCE(answered_at,0), COALESCE(pushed_at,0), chief_note, project, component, place, urgency, urgent_since, expires_at, pinned, stashed_at, record, next, agent_note, agent_closed_at`

func scanItem(sc interface{ Scan(...any) error }) (Item, error) {
	var it Item
	var opts string
	var blocking, physical int
	err := sc.Scan(&it.ID, &it.Kind, &it.Status, &it.Title, &it.Body, &opts, &it.Recommend, &blocking, &it.Blocks, &physical, &it.Due, &it.DedupeKey, &it.Source, &it.Machine, &it.SessionID, &it.Lead, &it.Cwd, &it.Quote, &it.CreatedAt, &it.UpdatedAt, &it.LastSeenAt, &it.MentionCount, &it.SnoozedUntil, &it.ResolvedAt, &it.Resolution, &it.Answer, &it.AnsweredAt, &it.PushedAt, &it.ChiefNote, &it.Project, &it.Component, &it.Place, &it.Urgency, &it.UrgentSince, &it.ExpiresAt, &it.Pinned, &it.StashedAt, &it.Record, &it.Next, &it.AgentNote, &it.AgentClosedAt)
	it.Blocking, it.Physical = blocking != 0, physical != 0
	_ = json.Unmarshal([]byte(opts), &it.Options)
	return it, err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// UpsertItem inserts it, or, when an active item already has the same
// dedupe key, records another mention of that item instead. It returns the
// stored item's id and whether it was newly created.
//
// On a key match only what the filer actually gave is changed (empty means
// "keep"): an agent re-filing to add detail can't accidentally lower its
// urgency. The project never changes on a re-file, fields the human set by
// hand (Pinned) are never overwritten, and an ongoing watchdog re-check
// never touches urgency.
func (s *Store) UpsertItem(it Item) (string, bool, error) {
	t := now()
	if it.CreatedAt == 0 {
		it.CreatedAt = t
	}
	if it.Status == "" {
		it.Status = "open"
	}
	if it.DedupeKey != "" {
		var id string
		err := s.DB.QueryRow(`SELECT id FROM items WHERE dedupe_key=? AND status IN ('maybe','open','snoozed','answered')`, it.DedupeKey).Scan(&id)
		if err == nil {
			if it.Ongoing {
				// A watchdog re-check of a condition that still holds: refresh
				// the wording, but only a changed title counts as a change, so
				// an unchanged queue stays unchanged (page reloads, context.json
				// resends and pushes all key off that).
				_, err = s.DB.Exec(`UPDATE items SET last_seen_at=?, mention_count=1,
					updated_at=CASE WHEN ?<>'' AND title<>? THEN ? ELSE updated_at END,
					title=CASE WHEN ?<>'' THEN ? ELSE title END,
					body=CASE WHEN ?<>'' THEN ? ELSE body END
					WHERE id=?`, t, it.Title, it.Title, t, it.Title, it.Title, it.Body, it.Body, id)
				return id, false, err
			}
			opts := ""
			if len(it.Options) > 0 {
				b, _ := json.Marshal(it.Options)
				opts = string(b)
			}
			urg := it.Urgency
			// SQLite evaluates every SET expression against the old row, so
			// the urgency comparisons below see the previous value. Raising
			// an item to "now" also brings it back from snoozed or the Stash:
			// the filer is saying it can't wait. (An answered item stays
			// answered: the human's answer is already on its way, and paging
			// them for it again would be noise.)
			const toNow = `?='now' AND urgency<>'now' AND instr(pinned,'urgency')=0`
			_, err = s.DB.Exec(`UPDATE items SET mention_count=mention_count+1, last_seen_at=?, updated_at=?,
				title=CASE WHEN ?<>'' THEN ? ELSE title END,
				body=CASE WHEN ?<>'' THEN ? ELSE body END,
				status=CASE WHEN status='maybe' AND ?='open' THEN 'open' WHEN `+toNow+` AND status='snoozed' THEN 'open' ELSE status END,
				snoozed_until=CASE WHEN `+toNow+` THEN NULL ELSE snoozed_until END,
				stashed_at=CASE WHEN `+toNow+` THEN 0 ELSE stashed_at END,
				kind=CASE WHEN ?<>'' THEN ? ELSE kind END,
				component=CASE WHEN ?<>'' AND instr(pinned,'component')=0 THEN ? ELSE component END,
				place=CASE WHEN ?<>'' AND instr(pinned,'place')=0 THEN ? ELSE place END,
				due=CASE WHEN ?<>'' THEN ? ELSE due END,
				recommend=CASE WHEN ?<>'' THEN ? ELSE recommend END,
				options=CASE WHEN ?<>'' THEN ? ELSE options END,
				blocks=CASE WHEN ?<>'' THEN ? ELSE blocks END,
				blocking=CASE WHEN ? THEN 1 ELSE blocking END,
				physical=CASE WHEN ? THEN 1 ELSE physical END,
				expires_at=CASE WHEN ?>0 THEN ? ELSE expires_at END,
				record=CASE WHEN ?<>'' THEN ? ELSE record END,
				session_id=CASE WHEN ?<>'' THEN ? ELSE session_id END,
				machine=CASE WHEN ?<>'' AND ?<>'' THEN ? ELSE machine END,
				cwd=CASE WHEN ?<>'' AND ?<>'' THEN ? ELSE cwd END,
				urgent_since=CASE WHEN `+toNow+` THEN ? ELSE urgent_since END,
				pushed_at=CASE WHEN `+toNow+` THEN NULL ELSE pushed_at END,
				urgency=CASE WHEN ?<>'' AND instr(pinned,'urgency')=0 THEN ? ELSE urgency END
				WHERE id=?`,
				t, t,
				it.Title, it.Title, it.Body, it.Body,
				it.Status, urg,
				urg,
				urg,
				it.Kind, it.Kind,
				it.Component, it.Component, it.Place, it.Place, it.Due, it.Due, it.Recommend, it.Recommend, opts, opts,
				it.Blocks, it.Blocks, boolInt(it.Blocking), boolInt(it.Physical), it.ExpiresAt, it.ExpiresAt,
				it.Record, it.Record,
				it.SessionID, it.SessionID, it.SessionID, it.Machine, it.Machine, it.SessionID, it.Cwd, it.Cwd,
				urg, t, urg, urg, urg, id)
			return id, false, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", false, err
		}
	}
	if it.Urgency == "" {
		it.Urgency = "normal"
	}
	if it.Urgency == "now" && it.UrgentSince == 0 {
		it.UrgentSince = t
	}
	opts, _ := json.Marshal(nonNil(it.Options))
	var dedupe any
	if it.DedupeKey != "" {
		dedupe = it.DedupeKey
	}
	var resolvedAt any
	if it.Status == "dismissed" || it.Status == "done" {
		resolvedAt = t
	}
	res, err := s.DB.Exec(`INSERT OR IGNORE INTO items(id, kind, status, title, body, options, recommend, blocking, blocks, physical, due, dedupe_key, source, machine, session_id, lead, cwd, quote, created_at, updated_at, last_seen_at,
		project, component, place, urgency, urgent_since, expires_at, resolution, resolved_at, record, next)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?, ?,?,?,?,?,?,?,?,?,?)`,
		it.ID, it.Kind, it.Status, it.Title, it.Body, string(opts), it.Recommend, boolInt(it.Blocking), it.Blocks, boolInt(it.Physical), it.Due, dedupe, it.Source, it.Machine, it.SessionID, it.Lead, it.Cwd, it.Quote, it.CreatedAt, t, t,
		it.Project, it.Component, it.Place, it.Urgency, it.UrgentSince, it.ExpiresAt, it.Resolution, resolvedAt, it.Record, it.Next)
	if err != nil {
		return "", false, err
	}
	n, _ := res.RowsAffected()
	return it.ID, n > 0, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (s *Store) GetItem(id string) (Item, bool, error) {
	it, err := scanItem(s.DB.QueryRow(`SELECT `+itemCols+` FROM items WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, false, nil
	}
	return it, err == nil, err
}

// Items lists items with one of the given statuses (all if none given).
func (s *Store) Items(statuses ...string) ([]Item, error) {
	q := `SELECT ` + itemCols + ` FROM items`
	var args []any
	if len(statuses) > 0 {
		q += ` WHERE status IN (` + strings.TrimSuffix(strings.Repeat("?,", len(statuses)), ",") + `)`
		for _, st := range statuses {
			args = append(args, st)
		}
	}
	q += ` ORDER BY created_at DESC`
	rows, err := s.DB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// SetStatus changes an item's status, logging the change so it can be undone.
func (s *Store) SetStatus(id, status, resolution, action string) error {
	return s.SetStatusWith(id, status, resolution, action, "")
}

// Closed statuses: the item no longer needs anyone.
func closedStatus(st string) bool { return st == "done" || st == "dismissed" || st == "expired" }

// SetStatusWith is SetStatus that also keeps a note in the decision log (the
// human's reason for a "not worth my time", for example).
func (s *Store) SetStatusWith(id, status, resolution, action, answer string) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var prev string
	if err := tx.QueryRow(`SELECT status FROM items WHERE id=?`, id).Scan(&prev); err != nil {
		return err
	}
	// Checked inside the transaction (one writer at a time), so two clicks
	// racing can't both close it.
	if closedStatus(status) && closedStatus(prev) && action != "" {
		return errors.New("this item is already closed")
	}
	t := now()
	var resolvedAt any
	if closedStatus(status) {
		resolvedAt = t
	}
	if _, err := tx.Exec(`UPDATE items SET status=?, resolution=CASE WHEN ?<>'' THEN ? ELSE resolution END, resolved_at=?, updated_at=?, snoozed_until=CASE WHEN ?='snoozed' THEN snoozed_until ELSE NULL END WHERE id=?`,
		status, resolution, resolution, resolvedAt, t, status, id); err != nil {
		if isDedupeConflict(err) {
			return fmt.Errorf("an active item with the same key already exists")
		}
		return err
	}
	if action != "" {
		if err := s.logDecision(tx, `INSERT INTO decisions(item_id, ts, action, answer, prev_status) VALUES (?,?,?,?,?)`, id, t, action, answer, prev); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func isDedupeConflict(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE")
}

// Snooze hides an item until t.
func (s *Store) Snooze(id string, until int64) error {
	if err := s.SetStatus(id, "snoozed", "", "snooze"); err != nil {
		return err
	}
	_, err := s.DB.Exec(`UPDATE items SET snoozed_until=? WHERE id=?`, until, id)
	return err
}

// WakeItem returns one snoozed item to the queue now.
func (s *Store) WakeItem(id string) error {
	_, err := s.DB.Exec(`UPDATE items SET status='open', snoozed_until=NULL, updated_at=? WHERE id=? AND status='snoozed'`, now(), id)
	return err
}

// Wake returns snoozed items whose time has come to the queue.
func (s *Store) Wake() (int, error) {
	res, err := s.DB.Exec(`UPDATE items SET status='open', snoozed_until=NULL, updated_at=? WHERE status='snoozed' AND snoozed_until <= ?`, now(), now())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// SetAnswer records the human's answer and marks the item answered.
func (s *Store) SetAnswer(id, answer, action string) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var prev string
	if err := tx.QueryRow(`SELECT status FROM items WHERE id=?`, id).Scan(&prev); err != nil {
		return err
	}
	// Checked here too, so an answer racing a close can't reopen it.
	if closedStatus(prev) {
		return errors.New("this item is already closed")
	}
	t := now()
	if _, err := tx.Exec(`UPDATE items SET status='answered', answer=?, answered_at=?, updated_at=? WHERE id=?`, answer, t, t, id); err != nil {
		return err
	}
	if err := s.logDecision(tx, `INSERT INTO decisions(item_id, ts, action, answer, prev_status) VALUES (?,?,?,?,?)`, id, t, action, answer, prev); err != nil {
		return err
	}
	return tx.Commit()
}

// Undo reverts the most recent decision on an item. It returns the action undone.
func (s *Store) Undo(id string) (string, error) { return s.UndoIf(id, 0) }

// UndoIf is Undo, but only if the latest decision is still the one with id
// expect (0: any). Two clicks racing can't undo two decisions.
func (s *Store) UndoIf(id string, expect int64) (string, error) {
	action, _, err := s.undo(id, expect, false)
	return action, err
}

// UndoAuto is UndoIf, and when the decision undone is the human's close of an
// item its agent closed too since, it takes back only theirs (toAgent): the
// item stays closed, by the agent (with its note), and nothing the human's
// close withdrew goes out; an answer still on its way is withdrawn, as the
// agent's close does. Decided and done in one transaction, so neither the
// agent's close nor the deliverer can come in between.
func (s *Store) UndoAuto(id string, expect int64) (action string, toAgent bool, err error) {
	return s.undo(id, expect, true)
}

func (s *Store) undo(id string, expect int64, auto bool) (action string, toAgent bool, err error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	var did, dts int64
	var prev, answer string
	err = tx.QueryRow(`SELECT id, action, prev_status, answer, ts FROM decisions WHERE item_id=? ORDER BY id DESC LIMIT 1`, id).Scan(&did, &action, &prev, &answer, &dts)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, errors.New("nothing to undo")
	}
	if err != nil {
		return "", false, err
	}
	if expect != 0 && did != expect {
		return "", false, errors.New("it changed meanwhile; look again")
	}
	// The agent closed it too, after this close (by the human) did.
	var cid, cts, agentAt int64
	var cur string
	tx.QueryRow(`SELECT id, ts FROM decisions WHERE item_id=? AND action<>'reclassify'
		AND NOT (action IN ('stash','unstash') AND prev_status IN ('done','dismissed','expired')) ORDER BY id DESC LIMIT 1`, id).Scan(&cid, &cts)
	tx.QueryRow(`SELECT status, agent_closed_at FROM items WHERE id=?`, id).Scan(&cur, &agentAt)
	toAgent = auto && cid == did && agentAt > 0 && agentAt >= cts && closedStatus(cur)
	var undeliverable int
	tx.QueryRow(`SELECT COUNT(*) FROM deliveries WHERE item_id=? AND status IN ('sent','confirmed') AND live_only=0 AND created_at>=? AND `+isAnswer, id, dts).Scan(&undeliverable)
	if undeliverable > 0 && (action == "answer" || action == "approve" || action == "decline" || action == "choose") {
		return "", false, errors.New("the answer has already been delivered to the agent; send a correction instead")
	}
	if action == "reclassify" {
		if err := undoReclassify(tx, id, answer); err != nil {
			return "", false, err
		}
		if _, err := tx.Exec(`DELETE FROM decisions WHERE id=?`, did); err != nil {
			return "", false, err
		}
		return action, toAgent, tx.Commit()
	}
	// A snooze can't be restored without its time: bring it back open.
	if prev == "snoozed" {
		prev = "open"
	}
	// A stash or unstash logs the item's earlier stash time as its answer.
	// Its status comes back only if the stash (or unstash) changed it, and
	// nothing has changed it since: a stash of an answered item mustn't undo
	// the delivery that confirmed meanwhile, or the agent's close.
	var stashedAt int64
	if action == "stash" || action == "unstash" {
		stashedAt, _ = strconv.ParseInt(answer, 10, 64)
		var cur string
		tx.QueryRow(`SELECT status FROM items WHERE id=?`, id).Scan(&cur)
		closedIt := action == "stash" && (prev == "open" || prev == "maybe") && cur == "done"
		doneIt := action == "unstash" && !closedStatus(prev) && cur == "done"
		if !closedIt && !doneIt {
			prev = cur
		}
	}
	// An answer whose delivery has confirmed since is delivered, not on its way.
	if prev == "answered" {
		var last string
		tx.QueryRow(`SELECT status FROM deliveries WHERE item_id=? AND live_only=0 AND `+isAnswer+` ORDER BY created_at DESC, rowid DESC LIMIT 1`, id).Scan(&last)
		if last == "confirmed" {
			prev = "delivered"
		}
	}
	status := prev
	if toAgent {
		status = "done"
	}
	// Back to an open state: the closing note no longer describes it.
	if _, err := tx.Exec(`UPDATE items SET status=?, snoozed_until=NULL, updated_at=?, answer=CASE WHEN ? IN ('answer','approve','decline','choose') THEN '' ELSE answer END,
		expires_at=CASE WHEN ?='expire' THEN 0 ELSE expires_at END,
		stashed_at=CASE WHEN ? IN ('stash','unstash') THEN ? ELSE stashed_at END,
		resolution=CASE WHEN ? IN ('open','answered','delivered','maybe','logged') THEN '' ELSE resolution END,
		agent_note=CASE WHEN ? IN ('open','answered','delivered','maybe','logged') THEN '' ELSE agent_note END,
		agent_closed_at=CASE WHEN ? IN ('open','answered','delivered','maybe','logged') THEN 0 ELSE agent_closed_at END,
		resolved_at=CASE WHEN ? IN ('done','dismissed','expired') THEN COALESCE(resolved_at, ?) ELSE NULL END WHERE id=?`, status, now(), action, action, action, stashedAt, status, status, status, status, now(), id); err != nil {
		if isDedupeConflict(err) {
			return "", false, errors.New("can't undo: an open item with the same key has been filed since")
		}
		return "", false, err
	}
	// Withdraw what the undone action queued (an answer, a "marked done", a
	// noise note); never another action's delivery, like an answer still on
	// its way when an expiry is undone.
	// (Only deliveries queued from that decision on: an earlier answer still
	// on its way stays.)
	var kinds []string
	switch {
	case action == "answer" || action == "approve" || action == "decline" || action == "choose":
		kinds = []string{"answer"}
	case action == "done" || action == "dismiss" || action == "unstash" || (action == "stash" && (prev == "open" || prev == "maybe")): // a stash that closed it queued a "marked done"; a close of a hand-off, a "stop"
		kinds = []string{"done"}
	case action == "noise":
		kinds = []string{"noise", "done"}
	}
	for _, kind := range kinds {
		tx.Exec(`DELETE FROM deliveries WHERE item_id=? AND status='pending' AND created_at>=? AND `+kindIs[kind], id, dts)
	}
	if toAgent {
		// Closed by the agent, as of when it closed it.
		if _, err := tx.Exec(`UPDATE items SET resolution=CASE WHEN agent_note<>'' THEN agent_note ELSE 'resolved by the agent' END,
			resolved_at=CASE WHEN agent_closed_at>0 THEN agent_closed_at ELSE resolved_at END, agent_note='', agent_closed_at=0 WHERE id=?`, id); err != nil {
			return "", false, err
		}
		const why = "the agent closed the item before it went out"
		if _, err := tx.Exec(`UPDATE deliveries SET withdrawn_by=0, error=? WHERE item_id=? AND status='dropped' AND withdrawn_by=?`, why, id, did); err != nil {
			return "", false, err
		}
		if _, err := tx.Exec(`UPDATE deliveries SET status='dropped', error=?, withdrawn_by=0 WHERE item_id=? AND status='pending' AND live_only=0 AND `+isAnswer, why, id); err != nil {
			return "", false, err
		}
	} else if _, err := tx.Exec(`UPDATE deliveries SET status='pending', error='', withdrawn_by=0 WHERE item_id=? AND status='dropped' AND withdrawn_by=?`, id, did); err != nil {
		// And put back what it withdrew (a hand-off the close stopped).
		return "", false, err
	}
	if _, err := tx.Exec(`DELETE FROM decisions WHERE id=?`, did); err != nil {
		return "", false, err
	}
	return action, toAgent, tx.Commit()
}

// ResolveBySession closes active items from the given sources for a session
// (for example a permission prompt, once the session has moved on).
func (s *Store) ResolveBySession(sessionID, resolution string, sources ...string) (int, error) {
	if sessionID == "" || len(sources) == 0 {
		return 0, nil
	}
	q := `UPDATE items SET status='done', resolution=?, resolved_at=?, updated_at=? WHERE session_id=? AND status IN ('open','maybe','snoozed') AND source IN (` + strings.TrimSuffix(strings.Repeat("?,", len(sources)), ",") + `)`
	args := []any{resolution, now(), now(), sessionID}
	for _, src := range sources {
		args = append(args, src)
	}
	res, err := s.DB.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// MarkPushed records that a push went out for these items.
func (s *Store) MarkPushed(ids []string) error {
	for _, id := range ids {
		if _, err := s.DB.Exec(`UPDATE items SET pushed_at=? WHERE id=?`, now(), id); err != nil {
			return err
		}
	}
	return nil
}

// ---- evidence -------------------------------------------------------------

type Evidence struct {
	SHA256, ItemID, Name, Mime string
	Size                       int64
	Fetched                    bool
	Gone                       bool // the file was gone from its machine before it was copied
}

func (s *Store) AddEvidence(e Evidence) error {
	_, err := s.DB.Exec(`INSERT OR IGNORE INTO evidence(sha256, item_id, name, mime, size) VALUES (?,?,?,?,?)`, e.SHA256, e.ItemID, e.Name, e.Mime, e.Size)
	return err
}

func (s *Store) Evidence(itemID string) ([]Evidence, error) {
	rows, err := s.DB.Query(`SELECT sha256, item_id, name, mime, size, fetched FROM evidence WHERE item_id=? ORDER BY name`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Evidence
	for rows.Next() {
		var e Evidence
		var f int
		if err := rows.Scan(&e.SHA256, &e.ItemID, &e.Name, &e.Mime, &e.Size, &f); err != nil {
			return nil, err
		}
		e.Fetched, e.Gone = f > 0, f < 0
		out = append(out, e)
	}
	return out, rows.Err()
}

// MissingBlobs lists evidence not yet copied to the server, by machine.
func (s *Store) MissingBlobs(machine string) ([]string, error) {
	rows, err := s.DB.Query(`SELECT DISTINCT e.sha256 FROM evidence e JOIN items i ON i.id=e.item_id WHERE e.fetched=0 AND i.machine=?`, machine)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return nil, err
		}
		out = append(out, sha)
	}
	return out, rows.Err()
}

func (s *Store) BlobFetched(sha string) error {
	_, err := s.DB.Exec(`UPDATE evidence SET fetched=1 WHERE sha256=?`, sha)
	return err
}

// BlobGone stops asking a machine for a blob it no longer has (its spool
// was cleared or the file deleted); the item says so instead of "copying".
func (s *Store) BlobGone(machine, sha string) error {
	_, err := s.DB.Exec(`UPDATE evidence SET fetched=-1 WHERE sha256=? AND fetched=0 AND item_id IN (SELECT id FROM items WHERE machine=?)`, sha, machine)
	return err
}

// ---- deliveries -----------------------------------------------------------

type Delivery struct {
	ID, ItemID, Machine, SessionID, Text, Nonce, Method, Status, Error string
	CreatedAt, SentAt, ConfirmedAt                                     int64
	Attempts                                                           int
	// LiveOnly deliveries go to a running session's mailbox or nowhere: never
	// pasted into tmux, never resuming an ended session.
	LiveOnly bool
	// Quiet deliveries never wake an idle session (see mailbox.Delivery).
	Quiet bool
	// Kind is what it carries: answer (the human's), done, noise or note.
	// Older rows have none; their text tells.
	Kind string
	// HoldUntil (unix milliseconds) keeps a pending delivery back until then,
	// so the human can still undo the decision it carries. 0: no hold.
	HoldUntil int64
	// Question is what the human asked (kind "ask"), as they typed it, for
	// the sheet; Text is the whole message the agent gets. AnsweredAt is
	// when the agent's answer was added to the item (0: not yet).
	Question   string
	AnsweredAt int64
	TalkID     string // the question it carries (Talk.ID)
	Refused    int    // how many times in a row its machine said it can't
	// FromMachine and FromSession are the agent that sent a message (kind
	// "message", from docket send); Question is then the address it used.
	FromMachine, FromSession string
	// LimitHitAt is the usage-limit stop a nudge (kind "limit") was made
	// for: the session's limit_hit_at then.
	LimitHitAt int64
}

const deliveryCols = `id, item_id, machine, session_id, text, nonce, method, status, error, created_at, COALESCE(sent_at,0), COALESCE(confirmed_at,0), attempts, live_only, quiet, kind, hold_until, question, answered_at, talk_id, refused, from_machine, from_session, limit_hit_at`

func scanDelivery(sc interface{ Scan(...any) error }) (Delivery, error) {
	var d Delivery
	var live, quiet int
	err := sc.Scan(&d.ID, &d.ItemID, &d.Machine, &d.SessionID, &d.Text, &d.Nonce, &d.Method, &d.Status, &d.Error, &d.CreatedAt, &d.SentAt, &d.ConfirmedAt, &d.Attempts, &live, &quiet, &d.Kind, &d.HoldUntil, &d.Question, &d.AnsweredAt, &d.TalkID, &d.Refused, &d.FromMachine, &d.FromSession, &d.LimitHitAt)
	d.LiveOnly, d.Quiet = live != 0, quiet != 0
	return d, err
}

func (s *Store) AddDelivery(d Delivery) error {
	return s.inTx(func(tx *sql.Tx) error { return insertDelivery(tx, d) })
}

func insertDelivery(tx *sql.Tx, d Delivery) error {
	_, err := tx.Exec(`INSERT INTO deliveries(id, item_id, machine, session_id, text, nonce, status, created_at, live_only, quiet, kind, hold_until, question, talk_id, from_machine, from_session, limit_hit_at) VALUES (?,?,?,?,?,?,'pending',?,?,?,?,?,?,?,?,?,?)`,
		d.ID, d.ItemID, d.Machine, d.SessionID, d.Text, d.Nonce, now(), boolInt(d.LiveOnly), boolInt(d.Quiet), d.Kind, d.HoldUntil, d.Question, d.TalkID, d.FromMachine, d.FromSession, d.LimitHitAt)
	return err
}

// MessagesSince counts the messages (docket send) one session sent since t
// (unix seconds), delivered or not.
func (s *Store) MessagesSince(machine, session string, t int64) int {
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM deliveries WHERE kind='message' AND from_machine=? AND from_session=? AND created_at>=?`, machine, session, t).Scan(&n)
	return n
}

// MachineMessagesSince counts the messages every session on one machine
// sent since t, refused ones included.
func (s *Store) MachineMessagesSince(machine string, t int64) int {
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM deliveries WHERE kind='message' AND from_machine=? AND created_at>=?`, machine, t).Scan(&n)
	return n
}

// MessagesTo counts the messages queued for one session since t: from one
// machine (onlyFrom), or from everyone.
func (s *Store) MessagesTo(machine, session, from string, onlyFrom bool, t int64) int {
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM deliveries WHERE kind='message' AND machine=? AND session_id=? AND (? = 0 OR from_machine=?) AND created_at>=?`,
		machine, session, boolInt(onlyFrom), from, t).Scan(&n)
	return n
}

// RefuseMessage records a message docket didn't pass on (it counts toward
// the sender's limits, like one it did).
func (s *Store) RefuseMessage(id, fromMachine, fromSession, to, why string) error {
	_, err := s.DB.Exec(`INSERT INTO deliveries(id, item_id, machine, session_id, text, nonce, status, error, created_at, kind, question, from_machine, from_session) VALUES (?,'','','','','','dropped',?,?,'message',?,?,?)`,
		id, why, now(), to, fromMachine, fromSession)
	return err
}

// WithdrawAnswers takes the human's answers to an item that haven't gone out
// yet off the queue: the item was closed first. by is the decision that
// closed it, and undoing that decision puts them back (UndoIf); 0 (the agent
// closed it) is for good.
func (s *Store) WithdrawAnswers(itemID string, by int64, why string) error {
	_, err := s.DB.Exec(`UPDATE deliveries SET status='dropped', error=?, withdrawn_by=? WHERE item_id=? AND status='pending' AND live_only=0 AND `+isAnswer, why, by, itemID)
	return err
}

// DeliveryDropped gives up on a delivery. A question for the agent that
// filed the item has nobody else to go to, so it fails, unless it got there.
// (A helper's goes to its next run.)
func (s *Store) DeliveryDropped(id, why string) error {
	err := s.inTx(func(tx *sql.Tx) error {
		if _, err := failQuestions(tx, why, `via='own' AND had='' AND id=(SELECT talk_id FROM deliveries WHERE id=?)`, id); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE deliveries SET status='dropped', error=? WHERE id=?`, why, id)
		return err
	})
	s.bumpTalk()
	return err
}

// Deliveries lists deliveries with the given status, oldest first.
func (s *Store) Deliveries(status string) ([]Delivery, error) {
	return s.deliveries(`WHERE status=? ORDER BY created_at`, status)
}

// LatestNudge returns the newest nudge (kind "limit") made for a session's
// usage-limit stop at hitAt, or ok=false.
func (s *Store) LatestNudge(sessionID string, hitAt int64) (Delivery, bool) {
	ds, err := s.deliveries(`WHERE session_id=? AND kind='limit' AND limit_hit_at=? ORDER BY created_at DESC, rowid DESC LIMIT 1`, sessionID, hitAt)
	if err != nil || len(ds) == 0 {
		return Delivery{}, false
	}
	return ds[0], true
}

// HasUnprocessed says whether records of a session are stored but not yet
// ingested.
func (s *Store) HasUnprocessed(sessionID string) bool {
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE processed=0 AND session_id=?`, sessionID).Scan(&n)
	return n > 0
}

// DueDeliveries lists the pending deliveries that may go out now, oldest
// first: none still held for an undo.
func (s *Store) DueDeliveries() ([]Delivery, error) {
	return s.deliveries(`WHERE status='pending' AND hold_until<=? ORDER BY created_at`, time.Now().UnixMilli())
}

func (s *Store) deliveries(where string, args ...any) ([]Delivery, error) {
	rows, err := s.DB.Query(`SELECT `+deliveryCols+` FROM deliveries `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delivery
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ClaimDelivery marks a pending delivery sent by method, if it's still as
// read (pending, after attempts tries): two overlapping laptop syncs can't
// both hand it out. It reports whether this call got it.
func (s *Store) ClaimDelivery(id string, attempts int, method string) bool {
	return s.ClaimDeliveryAck(id, attempts, method, false)
}

// ClaimDeliveryAck is ClaimDelivery for a laptop that acknowledges what it
// receives (ackDue): until it does, the delivery may be handed out again.
func (s *Store) ClaimDeliveryAck(id string, attempts int, method string, ackDue bool) bool {
	res, err := s.DB.Exec(`UPDATE deliveries SET status='sent', method=?, sent_at=?, tried_at=?, attempts=attempts+1, error='', ack_due=? WHERE id=? AND status='pending' AND attempts=?`, method, now(), now(), ackDue, id, attempts)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

// GetDelivery returns a delivery, or ok=false.
func (s *Store) GetDelivery(id string) (Delivery, bool) {
	ds, err := s.deliveries(`WHERE id=?`, id)
	if err != nil || len(ds) == 0 {
		return Delivery{}, false
	}
	return ds[0], true
}

func (s *Store) ItemDeliveries(itemID string) ([]Delivery, error) {
	return s.deliveries(`WHERE item_id=? ORDER BY created_at`, itemID)
}

// DeliverySent records a send attempt by method. It reports whether the
// human's close had withdrawn the delivery while it was on its way: it went
// out all the same (it's sent now, and no undo brings it back).
func (s *Store) DeliverySent(id, method string) (withdrawn bool, err error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var was string
	var by int64
	tx.QueryRow(`SELECT status, withdrawn_by FROM deliveries WHERE id=?`, id).Scan(&was, &by)
	if was == "dropped" && by == 0 {
		return false, nil // given up on (its session moved on, say): it stays so
	}
	// One its receipt confirmed meanwhile stays confirmed.
	if _, err := tx.Exec(`UPDATE deliveries SET status=CASE WHEN status='confirmed' THEN 'confirmed' ELSE 'sent' END, method=?, sent_at=?, attempts=attempts+1, error='', withdrawn_by=0 WHERE id=?`, method, now(), id); err != nil {
		return false, err
	}
	return by != 0 && (was == "dropped" || was == "confirmed"), tx.Commit()
}

// DeliveryStatus is a delivery's status ("" if there's none).
func (s *Store) DeliveryStatus(id string) string {
	var st string
	s.DB.QueryRow(`SELECT status FROM deliveries WHERE id=?`, id).Scan(&st)
	return st
}

// DeliveryTrying records that a try at sending this is starting: from now
// on, it may have arrived, whatever comes back. It reports whether to go
// ahead: not if it was withdrawn or confirmed meanwhile.
func (s *Store) DeliveryTrying(id string) bool {
	res, err := s.DB.Exec(`UPDATE deliveries SET tried_at=? WHERE id=? AND status IN ('pending','sent')`, now(), id)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

// DeliveryFailed records a failed attempt; the delivery stays pending.
// refused: its machine answered, and said it can't (Refused counts those in
// a row).
func (s *Store) DeliveryFailed(id, msg string, refused bool) error {
	_, err := s.DB.Exec(`UPDATE deliveries SET attempts=attempts+1, error=?, refused=CASE WHEN ? THEN refused+1 ELSE 0 END WHERE id=? AND status<>'dropped'`, msg, refused, id)
	return err
}

// ConfirmDelivery marks the delivery with this nonce confirmed and its item delivered.
func (s *Store) ConfirmDelivery(nonce string) (bool, error) { return s.ConfirmDeliveryBy(nonce, "") }

// ConfirmDeliveryBy is ConfirmDelivery by a session ("" if it didn't say
// which). A question it carries is that session's from then on.
func (s *Store) ConfirmDeliveryBy(nonce, sid string) (bool, error) {
	var id, itemID, talkID, to string
	err := s.DB.QueryRow(`SELECT id, item_id, talk_id, session_id FROM deliveries WHERE nonce=?`, nonce).Scan(&id, &itemID, &talkID, &to)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if talkID != "" {
		if err := s.inTx(func(tx *sql.Tx) error { return gotQuestion(tx, id, talkID, to, sid) }); err != nil {
			return false, err
		}
		s.bumpTalk()
	}
	t := now()
	res, err := s.DB.Exec(`UPDATE deliveries SET status='confirmed', confirmed_at=? WHERE id=? AND status!='confirmed'`, t, id)
	if err != nil {
		return false, err
	}
	// Only the item's latest answer arriving makes it delivered: not a
	// note's receipt, nor an older answer's seen again.
	if n, _ := res.RowsAffected(); n == 0 {
		return true, nil
	}
	var latest string
	s.DB.QueryRow(`SELECT id FROM deliveries WHERE item_id=? AND live_only=0 AND `+isAnswer+` ORDER BY created_at DESC, rowid DESC LIMIT 1`, itemID).Scan(&latest)
	if latest != id {
		return true, nil
	}
	_, err = s.DB.Exec(`UPDATE items SET status='delivered', updated_at=? WHERE id=? AND status='answered'`, t, itemID)
	return true, err
}

// ---- key/value ------------------------------------------------------------

func (s *Store) Get(k string) string {
	var v string
	s.DB.QueryRow(`SELECT v FROM kv WHERE k=?`, k).Scan(&v)
	return v
}

func (s *Store) Set(k, v string) error {
	_, err := s.DB.Exec(`INSERT INTO kv(k, v) VALUES (?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, v)
	return err
}

// Claim sets k to v if it isn't set yet, and reports whether this call did:
// of two at once, one does. An error is neither.
func (s *Store) Claim(k, v string) (bool, error) {
	res, err := s.DB.Exec(`INSERT INTO kv(k, v) VALUES (?,?) ON CONFLICT(k) DO NOTHING`, k, v)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Unset removes k.
func (s *Store) Unset(k string) { s.DB.Exec(`DELETE FROM kv WHERE k=?`, k) }

// Version is a counter bumped on every change the UI should show.
func (s *Store) Bump() {
	s.DB.Exec(`INSERT INTO kv(k, v) VALUES ('version', '1') ON CONFLICT(k) DO UPDATE SET v=CAST(CAST(v AS INTEGER)+1 AS TEXT)`)
}

// ---- jobs -----------------------------------------------------------------

// Job is a long-running piece of work a lead registered so docket can tell
// whether it is really still running.
type Job struct {
	Scope, Name, Machine, SessionID, Lead, Status, Note, Notified string
	Every                                                         int64 // expected seconds between beats
	StartedAt, LastBeatAt, EndedAt                                int64
}

const jobCols = `scope, name, machine, session_id, lead, status, note, notified, every, started_at, last_beat_at, COALESCE(ended_at,0)`

func scanJob(sc interface{ Scan(...any) error }) (Job, error) {
	var j Job
	err := sc.Scan(&j.Scope, &j.Name, &j.Machine, &j.SessionID, &j.Lead, &j.Status, &j.Note, &j.Notified, &j.Every, &j.StartedAt, &j.LastBeatAt, &j.EndedAt)
	return j, err
}

// JobRegister starts (or restarts) tracking a job.
func (s *Store) JobRegister(j Job, at int64) error {
	_, err := s.DB.Exec(`INSERT INTO jobs(scope, name, machine, session_id, lead, every, status, note, started_at, last_beat_at)
		VALUES (?,?,?,?,?,?,'running',?,?,?)
		ON CONFLICT(scope, name) DO UPDATE SET machine=excluded.machine, session_id=excluded.session_id, lead=excluded.lead,
		every=excluded.every, status='running', note=excluded.note, started_at=excluded.started_at, last_beat_at=excluded.last_beat_at,
		ended_at=NULL, notified=''`, j.Scope, j.Name, j.Machine, j.SessionID, j.Lead, j.Every, j.Note, at, at)
	return err
}

// JobBeat records that a job is alive.
func (s *Store) JobBeat(scope, name, note string, at int64) error {
	// A stale job that beats again goes back to running; its "stale" marker
	// stays until the watcher has closed the stall alert.
	_, err := s.DB.Exec(`UPDATE jobs SET last_beat_at=?, note=CASE WHEN ?<>'' THEN ? ELSE note END,
		status=CASE WHEN status='stale' THEN 'running' ELSE status END
		WHERE scope=? AND name=?`, at, note, note, scope, name)
	return err
}

// JobDone records that a job ended.
func (s *Store) JobDone(scope, name, note string, failed bool, at int64) error {
	status := "done"
	if failed {
		status = "failed"
	}
	_, err := s.DB.Exec(`UPDATE jobs SET status=?, ended_at=?, note=CASE WHEN ?<>'' THEN ? ELSE note END, notified='' WHERE scope=? AND name=?`,
		status, at, note, note, scope, name)
	return err
}

// Jobs lists jobs, running first, newest first.
func (s *Store) Jobs(limit int) ([]Job, error) {
	rows, err := s.DB.Query(`SELECT `+jobCols+` FROM jobs ORDER BY CASE status WHEN 'running' THEN 0 WHEN 'stale' THEN 1 ELSE 2 END, last_beat_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// SetJobState records a new status and which notification was sent.
func (s *Store) SetJobState(scope, name, status, notified string) error {
	_, err := s.DB.Exec(`UPDATE jobs SET status=?, notified=? WHERE scope=? AND name=?`, status, notified, scope, name)
	return err
}

// ---- quota and usage --------------------------------------------------------

type Quota struct {
	Machine, Account, Window string
	UsedPct                  float64
	ResetsAt, CapturedAt     int64
}

func (s *Store) SetQuota(q Quota) error {
	_, err := s.DB.Exec(`INSERT INTO quota(machine, account, win, used_pct, resets_at, captured_at) VALUES (?,?,?,?,?,?)
		ON CONFLICT(machine, win) DO UPDATE SET account=excluded.account, used_pct=excluded.used_pct, resets_at=excluded.resets_at, captured_at=excluded.captured_at
		WHERE excluded.captured_at >= quota.captured_at`, q.Machine, q.Account, q.Window, q.UsedPct, q.ResetsAt, q.CapturedAt)
	return err
}

func (s *Store) Quotas() ([]Quota, error) {
	rows, err := s.DB.Query(`SELECT machine, account, win, used_pct, resets_at, captured_at FROM quota ORDER BY account, machine, win`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Quota
	for rows.Next() {
		var q Quota
		if err := rows.Scan(&q.Machine, &q.Account, &q.Window, &q.UsedPct, &q.ResetsAt, &q.CapturedAt); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

type Usage struct {
	Machine, SessionID, Day, Cwd         string
	Input, Output, CacheWrite, CacheRead int64
}

// SetUsage stores a session's token totals for one day (replacing earlier
// totals for that day: the machine reports cumulative per-day numbers).
func (s *Store) SetUsage(u Usage) error {
	_, err := s.DB.Exec(`INSERT INTO usage(machine, session_id, day, cwd, input, output, cache_write, cache_read) VALUES (?,?,?,?,?,?,?,?)
		ON CONFLICT(machine, session_id, day) DO UPDATE SET cwd=excluded.cwd, input=excluded.input, output=excluded.output,
		cache_write=excluded.cache_write, cache_read=excluded.cache_read`, u.Machine, u.SessionID, u.Day, u.Cwd, u.Input, u.Output, u.CacheWrite, u.CacheRead)
	return err
}

// UsageSince sums usage per (machine, session) from day onwards.
func (s *Store) UsageSince(day string) ([]Usage, error) {
	rows, err := s.DB.Query(`SELECT machine, session_id, MAX(cwd), SUM(input), SUM(output), SUM(cache_write), SUM(cache_read) FROM usage WHERE day >= ? GROUP BY machine, session_id`, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Usage
	for rows.Next() {
		var u Usage
		if err := rows.Scan(&u.Machine, &u.SessionID, &u.Cwd, &u.Input, &u.Output, &u.CacheWrite, &u.CacheRead); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// SetChiefNote stores the chief of staff's annotation on an item.
func (s *Store) SetChiefNote(id, note string) error {
	_, err := s.DB.Exec(`UPDATE items SET chief_note=?, updated_at=? WHERE id=?`, note, now(), id)
	return err
}

// AgentClose applies an agent's docket done to an item, in one transaction
// (so an Undo of the human's close can't come in between): one still open
// (or waiting on the agent) is closed with its note, withdrawing an answer
// still on its way; one the human closed (humanClosed says which closes are
// theirs) keeps the agent's close beside theirs, with kept for its note.
// Anything else is left.
func (s *Store) AgentClose(id, note, kept string, humanClosed func(action, prev string) bool) error {
	_, err := s.AgentCloses(id, note, kept, humanClosed)
	return err
}

// AgentCloses is AgentClose, also saying whether this closed the item (it
// was open), rather than leaving it as another close left it.
func (s *Store) AgentCloses(id, note, kept string, humanClosed func(action, prev string) bool) (closed bool, err error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var status string
	if err := tx.QueryRow(`SELECT status FROM items WHERE id=?`, id).Scan(&status); err != nil {
		return false, err
	}
	t := now()
	switch status {
	case "done", "dismissed":
		var action, prev string
		tx.QueryRow(`SELECT action, prev_status FROM decisions WHERE item_id=? AND action<>'reclassify'
			AND NOT (action IN ('stash','unstash') AND prev_status IN ('done','dismissed','expired')) ORDER BY id DESC LIMIT 1`, id).Scan(&action, &prev)
		if !humanClosed(action, prev) {
			return false, nil
		}
		// A second done without a note keeps the first one's.
		if _, err := tx.Exec(`UPDATE items SET agent_note=CASE WHEN ?<>'' THEN ? ELSE agent_note END, agent_closed_at=?, updated_at=? WHERE id=?`, kept, kept, t, t, id); err != nil {
			return false, err
		}
	case "maybe", "open", "snoozed", "answered", "delivered":
		res := note
		if res == "" {
			res = "resolved by the agent"
		}
		if _, err := tx.Exec(`UPDATE items SET status='done', resolution=?, resolved_at=?, updated_at=?, snoozed_until=NULL WHERE id=?`, res, t, t, id); err != nil {
			return false, err
		}
		closed = true
		// An answer still on its way would only resume a finished session
		// with a question that's settled.
		if _, err := tx.Exec(`UPDATE deliveries SET status='dropped', error='the agent closed the item before it went out', withdrawn_by=0 WHERE item_id=? AND status='pending' AND live_only=0 AND `+isAnswer, id); err != nil {
			return false, err
		}
	default:
		return false, nil
	}
	return closed, tx.Commit()
}

// SetAgentClose records that the agent closed an item the human had
// already closed, with its note ("" if none): it's kept beside the human's
// close.
func (s *Store) SetAgentClose(id, note string) error {
	// A second done without a note keeps the first one's.
	_, err := s.DB.Exec(`UPDATE items SET agent_note=CASE WHEN ?<>'' THEN ? ELSE agent_note END, agent_closed_at=?, updated_at=? WHERE id=?`, note, note, now(), now(), id)
	return err
}

// SetRecord stores where an item's full version lives in the project. It
// works on a closed item too: the agent may say where the record is later.
func (s *Store) SetRecord(id, record string) error {
	_, err := s.DB.Exec(`UPDATE items SET record=?, updated_at=?, last_seen_at=? WHERE id=?`, record, now(), now(), id)
	return err
}

// AppendToItem adds details or evidence an agent sent later.
func (s *Store) AppendToItem(id, text string) error {
	_, err := s.DB.Exec(`UPDATE items SET body=CASE WHEN body='' THEN ? ELSE body || char(10) || char(10) || ? END, updated_at=?, last_seen_at=? WHERE id=?`,
		text, text, now(), now(), id)
	return err
}

// ---- brain: corrections, decisions, rules ---------------------------------

// AddCorrection logs a prompt in which the human corrected or redirected an agent.
func (s *Store) AddCorrection(ts int64, text, context string) error {
	_, err := s.DB.Exec(`INSERT INTO decisions(item_id, ts, action, answer, context) VALUES ('', ?, 'correction', ?, ?)`, ts, text, context)
	return err
}

// Decision is one logged human decision or correction.
type Decision struct {
	ItemID, Action, Answer, Context, Title string
	TS                                     int64
}

// DecisionsSince returns decisions and corrections since ts, oldest first.
func (s *Store) DecisionsSince(ts int64, limit int) ([]Decision, error) {
	rows, err := s.DB.Query(`SELECT d.item_id, d.action, d.answer, d.context, COALESCE(i.title,''), d.ts FROM decisions d
		LEFT JOIN items i ON i.id = d.item_id WHERE d.ts >= ? AND d.action IN ('answer','approve','decline','choose','correction','dismiss','noise')
		AND COALESCE(i.source,'') <> 'email' -- email corrections teach triage, not the coding agents' rules
		ORDER BY d.ts LIMIT ?`, ts, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Decision
	for rows.Next() {
		var d Decision
		if err := rows.Scan(&d.ItemID, &d.Action, &d.Answer, &d.Context, &d.Title, &d.TS); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

type Rule struct {
	ID, Text, Scope, Status, Evidence string
	CreatedAt, UpdatedAt              int64
}

func (s *Store) SetRule(r Rule) error {
	t := now()
	_, err := s.DB.Exec(`INSERT INTO rules(id, text, scope, status, evidence, created_at, updated_at) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET text=excluded.text, scope=excluded.scope, status=excluded.status, evidence=excluded.evidence, updated_at=excluded.updated_at`,
		r.ID, r.Text, r.Scope, r.Status, r.Evidence, t, t)
	return err
}

// DeleteRule forgets a rule decision (its approval or rejection was undone).
func (s *Store) DeleteRule(id string) error {
	_, err := s.DB.Exec(`DELETE FROM rules WHERE id=?`, id)
	return err
}

// Rules lists rules with the given status (all if empty), oldest first.
func (s *Store) Rules(status string) ([]Rule, error) {
	q := `SELECT id, text, scope, status, evidence, created_at, updated_at FROM rules`
	var args []any
	if status != "" {
		q += ` WHERE status=?`
		args = append(args, status)
	}
	rows, err := s.DB.Query(q+` ORDER BY created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rule
	for rows.Next() {
		var r Rule
		if err := rows.Scan(&r.ID, &r.Text, &r.Scope, &r.Status, &r.Evidence, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// EverFiled reports whether any item, in any status, has had this dedupe key.
func (s *Store) EverFiled(key string) bool {
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM items WHERE dedupe_key = ?`, key).Scan(&n)
	return n > 0
}

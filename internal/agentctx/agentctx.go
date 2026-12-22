// Package agentctx is what an agent machine knows about the queue without
// asking the server: the projects that exist, which folders belong to which
// project, and the machine's own open items. The server writes it to
// ~/.docket/context.json on every machine (the same way it writes rules.md);
// the CLI reads it to check project names, pick a project for a folder and
// list open items. A small local overlay covers what this machine filed or
// closed since the last copy arrived.
package agentctx

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/blobspire/docket/internal/config"
)

// Context is the file the server sends each machine.
type Context struct {
	AsOf     int64             `json:"as_of"`
	Person   string            `json:"person,omitempty"`
	Machine  string            `json:"machine,omitempty"`
	Timezone string            `json:"timezone,omitempty"` // the human's, for dates like "today"
	Projects []Project         `json:"projects"`
	Places   []string          `json:"places,omitempty"`
	Dirs     []Dir             `json:"dirs,omitempty"`  // this machine's folders only
	Leads    map[string]string `json:"leads,omitempty"` // lead name → project
	Open     []Item            `json:"open,omitempty"`  // this machine's open items only
	// Delivered is this machine's items with a key whose answer reached
	// their agent (the last 30 days'): docket done --key closes one of
	// these before another session's open item.
	Delivered []Item   `json:"delivered,omitempty"`
	Seen      []string `json:"seen,omitempty"`  // ids (items, aliases, done/project records) from this machine the server has processed lately
	Ideas     []Idea   `json:"ideas,omitempty"` // the human's saved ideas, every project (docket ideas)
	Peers     []Peer   `json:"peers,omitempty"` // running sessions on every machine, for docket send (docket peers)
	Machines  []string `json:"machines,omitempty"`
	Shared    bool     `json:"shared,omitempty"` // other people use this machine
}

// Peer is a running agent session that docket send can reach, on this
// machine or another one.
type Peer struct {
	Machine string `json:"machine"`
	ID      string `json:"id"`              // the full session id
	Name    string `json:"name,omitempty"`  // its name, as its agent CLI shows it ("" if unnamed)
	Agent   string `json:"agent,omitempty"` // its agent CLI: "" (Claude Code), "codex" or "opencode"
	Project string `json:"project,omitempty"`
	Dir     string `json:"dir,omitempty"` // its working folder
	// Shared: its machine is shared with other people, so what's sent there
	// lands in files on a computer you don't control alone.
	Shared bool `json:"shared,omitempty"`
}

// Ref is the short id docket prints for a session (RefOf).
func (p Peer) Ref() string { return RefOf(p.ID) }

// RefOf is the short id docket prints for a session: 8 characters of its id,
// the first, or the last for an id that starts with the time it was made
// (OpenCode's ses_…, Codex's time-ordered UUIDs), where sessions started
// close together share the first.
func RefOf(id string) string {
	if len(id) <= 8 {
		return id
	}
	if timeFirst(id) {
		return strings.ToLower(id[len(id)-8:])
	}
	return id[:8]
}

func timeFirst(id string) bool {
	return strings.HasPrefix(id, "ses_") || (len(id) == 36 && id[8] == '-' && id[14] == '7')
}

// RefMatch reports an id that ref names, regardless of case: the whole id,
// or its start (its end, as printed, for an id that starts with the time it
// was made, which anyone can guess).
func RefMatch(id, ref string) bool {
	if ref == "" || len(ref) > len(id) {
		return false
	}
	if strings.EqualFold(id, ref) {
		return true
	}
	if timeFirst(id) {
		return len(ref) >= 8 && strings.EqualFold(id[len(id)-len(ref):], ref)
	}
	return strings.EqualFold(id[:len(ref)], ref)
}

// Address is how docket send names this session: machine:name, or
// machine:ref when it has no name.
func (p Peer) Address() string {
	if p.Name != "" {
		return p.Machine + ":" + p.Name
	}
	return p.Machine + ":" + p.Ref()
}

// Idea is one idea the human dictated and saved for later.
type Idea struct {
	ID        string `json:"id"`
	Project   string `json:"project"`
	Title     string `json:"title"`
	Body      string `json:"body,omitempty"`
	Note      string `json:"note,omitempty"` // what an agent found, if one looked
	CreatedAt int64  `json:"created_at"`
}

type Project struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Components  []string `json:"components,omitempty"`
	Places      []string `json:"places,omitempty"`
	Open        int      `json:"open"`
}

type Dir struct {
	Dir     string `json:"dir"`
	Project string `json:"project"`
}

type Item struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Kind      string   `json:"kind,omitempty"`
	Project   string   `json:"project,omitempty"`
	Urgency   string   `json:"urgency,omitempty"`
	Key       string   `json:"key,omitempty"` // as the agent gave it (without docket's scope prefix)
	SessionID string   `json:"session_id,omitempty"`
	CreatedAt int64    `json:"created_at"`
	UpdatedAt int64    `json:"updated_at,omitempty"` // Delivered only: when its answer arrived
	Aliases   []string `json:"aliases,omitempty"`    // other ids agents were told for it (re-filings)
	Record    string   `json:"record,omitempty"`     // overlay only: the filing's record id
	// Seq numbers overlay entries in the order they were written, which is
	// how docket before v0.10.3 replays them (kept so a rollback within a
	// day and a half still reads them right). ByRecord marks an entry this
	// docket wrote, replayed by its record id instead.
	Seq      int64 `json:"seq,omitempty"`
	ByRecord bool  `json:"by_record,omitempty"`
	// Open only, for an item moved to another project since: the project
	// its key was filed in, and that it was moved (docket done --key).
	KeyProject string `json:"key_project,omitempty"`
	Moved      bool   `json:"moved,omitempty"`
	// Delivered only: the folder it was filed from, and whether the session
	// that filed it has ended (docket done --key with no project).
	Dir   string `json:"dir,omitempty"`
	Ended bool   `json:"ended,omitempty"`
}

// Path is ~/.docket/context.json.
func Path() string { return filepath.Join(config.Home(), "context.json") }

// Load reads the context; ok is false when none has arrived yet.
func Load() (Context, bool) {
	var c Context
	b, err := os.ReadFile(Path())
	if err != nil || json.Unmarshal(b, &c) != nil {
		return Context{}, false
	}
	return c, true
}

// Write replaces the context atomically (the server calls this through
// `docket context put`, or directly for its own machine).
func Write(data []byte) error {
	var c Context
	if err := json.Unmarshal(data, &c); err != nil {
		return err
	}
	if err := os.MkdirAll(config.Home(), 0o700); err != nil {
		return err
	}
	tmp := Path() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, Path())
}

// Hash identifies a context's content.
func Hash(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:8])
}

// CurrentHash is the hash of the context on disk ("" if none).
func CurrentHash() string {
	b, err := os.ReadFile(Path())
	if err != nil {
		return ""
	}
	return Hash(b)
}

// ProjectForDir finds the project of the deepest mapped folder containing dir.
func (c Context) ProjectForDir(dirs ...string) string {
	for _, d := range dirs {
		d = strings.TrimRight(d, "/")
		if d == "" {
			continue
		}
		best, bestLen := "", -1
		for _, m := range c.Dirs {
			if (d == m.Dir || strings.HasPrefix(d, m.Dir+"/")) && len(m.Dir) > bestLen {
				best, bestLen = m.Project, len(m.Dir)
			}
		}
		if best != "" {
			return best
		}
	}
	return ""
}

// Location is the human's time zone, for dates like "today" and "tomorrow"
// (the agent's machine may be on UTC).
func (c Context) Location() *time.Location {
	if c.Timezone != "" {
		if l, err := time.LoadLocation(c.Timezone); err == nil {
			return l
		}
	}
	return time.Local
}

// HasProject reports whether a project by that name exists.
func (c Context) HasProject(name string) bool {
	for _, p := range c.Projects {
		if p.Name == name {
			return true
		}
	}
	return false
}

// ---- local overlay ------------------------------------------------------------

// Overlay is what this machine did that the server may not have processed
// yet. Each entry carries the id of the filing it came from; once that id is
// in the context's Seen list, the server's copy is authoritative.
type Overlay struct {
	Filed    []Item     `json:"filed,omitempty"`
	Closed   []Closed   `json:"closed,omitempty"`
	Projects []NewThing `json:"projects,omitempty"`
	Dirs     []NewThing `json:"dirs,omitempty"`
	// Progress is the progress entries this machine posted: there's
	// nothing to close on one (docket done says so).
	Progress []NewThing `json:"progress,omitempty"`
	// Seq is the last entry's number (Item.Seq).
	Seq int64 `json:"seq,omitempty"`
}

// Closed is an item this machine closed with `docket done`: the item's id
// when the CLI could tell which one, else the key (and project) it gave.
type Closed struct {
	ID       string `json:"id,omitempty"`
	Key      string `json:"key,omitempty"`
	Project  string `json:"project,omitempty"`
	RecordID string `json:"record"` // the done record; once seen, the server's copy is the truth
	At       int64  `json:"at"`
	Seq      int64  `json:"seq,omitempty"`       // as Item.Seq
	ByRecord bool   `json:"by_record,omitempty"` // as Item.ByRecord
}

// Retention is how long overlay entries count. It is shorter than the window
// the server reports as seen (at least 48 hours), so an entry never outlives
// the server's acknowledgement of it.
const Retention = 36 * time.Hour

// NewThing is a project, or a folder's default project, this machine
// introduced with a filing.
type NewThing struct {
	Name        string `json:"name"` // project name; for a folder, the folder
	Project     string `json:"project,omitempty"`
	Description string `json:"description,omitempty"`
	ID          string `json:"id"` // the filing that introduced it
	At          int64  `json:"at"`
}

func overlayPath() string { return filepath.Join(config.Home(), "state", "local.json") }

func LoadOverlay() Overlay {
	var o Overlay
	if b, err := os.ReadFile(overlayPath()); err == nil {
		json.Unmarshal(b, &o)
	}
	return o
}

// Remember applies f to the overlay and saves it, under a lock so parallel
// filings don't lose each other's entries. Entries older than two days are
// dropped: by then the server has long caught up.
func Remember(f func(*Overlay)) error {
	dir := filepath.Dir(overlayPath())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "local.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	// Filing must never hang: if another docket holds the lock for long
	// (stopped mid-write, say), give up on the local record.
	locked := false
	for deadline := time.Now().Add(3 * time.Second); !locked && time.Now().Before(deadline); {
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			locked = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !locked {
		return errors.New("another docket process holds the local record")
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	o := LoadOverlay()
	nf, nc := len(o.Filed), len(o.Closed)
	f(&o)
	for i := nf; i < len(o.Filed); i++ {
		o.Seq++
		o.Filed[i].Seq, o.Filed[i].ByRecord = o.Seq, true
	}
	for i := nc; i < len(o.Closed); i++ {
		o.Seq++
		o.Closed[i].Seq, o.Closed[i].ByRecord = o.Seq, true
	}
	cut := time.Now().Add(-Retention).Unix()
	o.Filed = keep(o.Filed, func(it Item) bool { return it.CreatedAt >= cut })
	o.Closed = keep(o.Closed, func(c Closed) bool { return c.At >= cut })
	o.Projects = keep(o.Projects, func(p NewThing) bool { return p.At >= cut })
	o.Dirs = keep(o.Dirs, func(d NewThing) bool { return d.At >= cut })
	o.Progress = keep(o.Progress, func(p NewThing) bool { return p.At >= cut })
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".local-*.json")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	tmp.Close()
	return os.Rename(tmp.Name(), overlayPath())
}

func keep[T any](xs []T, ok func(T) bool) []T {
	var out []T
	for _, x := range xs {
		if ok(x) {
			out = append(out, x)
		}
	}
	return out
}

// Merged is the context with this machine's not-yet-processed filings,
// closings, new projects and folder defaults applied on top. Entries the
// server has processed (their id is in Seen) or that are past Retention
// are ignored: the server's copy is the truth for those.
func (c Context) Merged(o Overlay) Context {
	seen := map[string]bool{}
	for _, id := range c.Seen {
		seen[id] = true
	}
	cut := time.Now().Add(-Retention).Unix()
	out := c
	out.Projects = append([]Project(nil), c.Projects...)
	for _, p := range o.Projects {
		if p.At >= cut && !seen[p.ID] && !out.HasProject(p.Name) {
			out.Projects = append(out.Projects, Project{Name: p.Name, Description: p.Description})
		}
	}
	// The server's mapping wins a tie on the same folder; an overlay entry
	// still wins for a deeper folder (ProjectForDir picks the deepest).
	out.Dirs = append([]Dir(nil), c.Dirs...)
	for _, d := range o.Dirs {
		if d.At >= cut && !seen[d.ID] && !c.HasDir(d.Name) {
			out.Dirs = append(out.Dirs, Dir{Dir: d.Name, Project: d.Project})
		}
	}

	// The open items are the server's, then this machine's filings and
	// closings it hasn't seen yet, replayed in the order they were made:
	//   - a filing with the key of an open item updates that item (the
	//     server merges it in), so it's one entry, not two. The entry goes
	//     by the newest filing's id: if the server merges it, that id is an
	//     alias of the open item; if this copy is stale and the item was
	//     closed meanwhile, it's the new item. Either way docket done and
	//     docket add with it reach the right one.
	//   - a closing removes the entry it names (by any of its ids), or the
	//     entries with its key that existed before it.
	type entry struct {
		Item
		ids   []string // every id it's known by here
		local bool     // filed on this machine, unseen by the server
		gone  bool
	}
	have := map[string]bool{}
	var entries []*entry
	for _, it := range c.Open {
		have[it.ID] = true
		for _, a := range it.Aliases {
			have[a] = true
		}
		entries = append(entries, &entry{Item: it, ids: append([]string{it.ID}, it.Aliases...)})
	}
	type event struct {
		rec     string // its record's id
		seq     int64  // an older docket's order
		mine    bool   // written by this docket: by record id
		at      int64
		filing  *Item
		closing *Closed
	}
	var events []event
	for i := range o.Filed {
		it := &o.Filed[i]
		if it.CreatedAt >= cut && !seen[it.ID] && !have[it.ID] {
			events = append(events, event{rec: it.Record, seq: it.Seq, mine: it.ByRecord, at: it.CreatedAt, filing: it})
		}
	}
	for i := range o.Closed {
		x := &o.Closed[i]
		if x.At >= cut && (x.RecordID == "" || !seen[x.RecordID]) {
			events = append(events, event{rec: x.RecordID, seq: x.Seq, mine: x.ByRecord, at: x.At, closing: x})
		}
	}
	// In the order the server applies them: by record id (a ULID, so in
	// the order they were made, whichever docket process wrote its entry
	// here first). Older dockets' entries came before any of this one's:
	// first those with neither (by time, a filing before a closing in the
	// same second), then those numbered in the order they were written
	// (seq; their filings had no record id).
	era := func(e event) int {
		switch {
		case e.mine && e.rec != "":
			return 2
		case e.seq > 0:
			return 1
		case e.rec == "":
			return 0
		}
		return 2
	}
	sort.SliceStable(events, func(a, b int) bool {
		ea, eb := events[a], events[b]
		if era(ea) != era(eb) {
			return era(ea) < era(eb)
		}
		if era(ea) == 1 && ea.seq != eb.seq {
			return ea.seq < eb.seq
		}
		if era(ea) == 2 && ea.rec != eb.rec {
			return ea.rec < eb.rec
		}
		if ea.at != eb.at {
			return ea.at < eb.at
		}
		return ea.filing != nil && eb.closing != nil
	})
	// The entry a filing merges into, as the server finds it: by its key's
	// project, else one moved into the project (this session's first).
	live := func(key, project, session string) *entry {
		if key == "" {
			return nil
		}
		for _, e := range entries {
			if !e.gone && e.Key == key && firstNonEmpty(e.KeyProject, e.Project) == project {
				return e
			}
		}
		if project == "" || project == unsorted {
			return nil
		}
		var best *entry
		for _, e := range entries {
			if e.gone || e.Key != key || !e.Moved || e.Project != project {
				continue
			}
			mineE, mineB := session != "" && e.SessionID == session, best != nil && session != "" && best.SessionID == session
			if best == nil || (mineE && !mineB) || (mineE == mineB && (e.CreatedAt > best.CreatedAt || (e.CreatedAt == best.CreatedAt && e.ID > best.ID))) {
				best = e
			}
		}
		return best
	}
	for _, ev := range events {
		if it := ev.filing; it != nil {
			if e := live(it.Key, it.Project, it.SessionID); e != nil {
				e.Aliases = append(e.Aliases, e.ID)
				e.ID, e.Title, e.local = it.ID, it.Title, true
				e.ids = append(e.ids, it.ID)
				if it.Urgency != "" { // empty: not given, the old one stands
					e.Urgency = it.Urgency
				}
				continue
			}
			n := *it
			if n.Urgency == "" {
				n.Urgency = "normal"
			}
			entries = append(entries, &entry{Item: n, ids: []string{it.ID}, local: true})
			continue
		}
		x := ev.closing
		for _, e := range entries {
			if e.gone {
				continue
			}
			if x.ID != "" {
				e.gone = slices.Contains(e.ids, x.ID)
			} else if x.Key != "" && x.Key == e.Key && (x.Project == "" || x.Project == firstNonEmpty(e.KeyProject, e.Project)) {
				// One the server made after this closing (filed again from
				// elsewhere) isn't the one it closed.
				e.gone = e.local || e.CreatedAt < x.At
			}
		}
	}
	var open []Item
	for _, e := range entries {
		if !e.gone {
			e.Item.Record, e.Item.Seq, e.Item.ByRecord = "", 0, false
			open = append(open, e.Item)
		}
	}
	out.Open = open
	// A delivered item this machine closed since (by id: KeyTarget found
	// it) isn't a target any more.
	out.Delivered = nil
	for _, it := range c.Delivered {
		closed := false
		for _, ev := range events {
			if ev.closing != nil && ev.closing.ID != "" && ev.closing.ID == it.ID {
				closed = true
			}
		}
		if !closed {
			out.Delivered = append(out.Delivered, it)
		}
	}
	return out
}

// IsProgress reports a progress entry this machine posted lately.
func (o Overlay) IsProgress(id string) bool {
	for _, p := range o.Progress {
		if p.ID == id {
			return true
		}
	}
	return false
}

// HasDir reports whether this exact folder has a project.
func (c Context) HasDir(dir string) bool {
	dir = strings.TrimRight(dir, "/")
	for _, d := range c.Dirs {
		if d.Dir == dir {
			return true
		}
	}
	return false
}

// KeyTarget is the item `docket done --key k` will close, as the server
// (ingest's cli.done) picks it: the open item in the given project; unless
// the project was named explicitly, this session's newest open one; this
// session's delivered one (the project's, then, unless it was named, any);
// the machine's delivered one in the project from the last week; unless
// the project was named,
// the machine's newest open one; with no project, the one delivered item
// with the key filed from dir by a session that has ended. A delivered
// target isn't in Open, so docket list hides nothing for it.
func (c Context) KeyTarget(k, project string, explicit bool, session, dir string) (Item, bool) {
	// newest picks as the server's queries order: the latest time, then
	// the higher id.
	newest := func(items []Item, at func(Item) int64, ok func(Item) bool) (Item, bool) {
		var best Item
		found := false
		for _, it := range items {
			if it.Key != k || !ok(it) {
				continue
			}
			if !found || at(it) > at(best) || (at(it) == at(best) && it.ID > best.ID) {
				best, found = it, true
			}
		}
		return best, found
	}
	created := func(it Item) int64 { return it.CreatedAt }
	updated := func(it Item) int64 { return it.UpdatedAt }
	inProject := func(it Item) bool { return it.Project == project }
	mine := func(it Item) bool { return session != "" && it.SessionID == session }
	if project != "" {
		// Its key's project (where it was filed, wherever it is now), then
		// one moved into the project: this session's, then the machine's.
		keyProject := func(it Item) bool { return firstNonEmpty(it.KeyProject, it.Project) == project }
		if it, ok := newest(c.Open, created, keyProject); ok {
			return it, true
		}
		moved := func(it Item) bool { return it.Moved && it.Project == project && project != unsorted }
		if it, ok := newest(c.Open, created, func(it Item) bool { return moved(it) && mine(it) }); ok {
			return it, true
		}
		if it, ok := newest(c.Open, created, moved); ok {
			return it, true
		}
	}
	if !explicit {
		if it, ok := newest(c.Open, created, mine); ok {
			return it, true
		}
	}
	if project != "" {
		if it, ok := newest(c.Delivered, updated, func(it Item) bool { return mine(it) && inProject(it) }); ok {
			return it, true
		}
	}
	if !explicit {
		if it, ok := newest(c.Delivered, updated, mine); ok {
			return it, true
		}
	}
	// Another session's: within a week (a session cleared or resumed under
	// a new id).
	week := time.Now().Add(-7 * 24 * time.Hour).Unix()
	if project != "" {
		if it, ok := newest(c.Delivered, updated, func(it Item) bool { return inProject(it) && it.UpdatedAt >= week }); ok {
			return it, true
		}
	}
	if explicit {
		return Item{}, false
	}
	if it, ok := newest(c.Open, created, func(Item) bool { return true }); ok {
		return it, true
	}
	// No project at all: the one delivered item with the key filed from
	// this folder by a session that has ended.
	if project != "" || dir == "" {
		return Item{}, false
	}
	var match []Item
	for _, it := range c.Delivered {
		if it.Key == k && it.Dir == dir && it.Ended && it.UpdatedAt >= week {
			match = append(match, it)
		}
	}
	if len(match) != 1 {
		return Item{}, false
	}
	return match[0], true
}

// MatchID finds the peers an address names by id alone: a [ref] or a bare
// id of at least 8 characters, after an optional "<machine>:". Names don't
// count, so only someone who was given the address can use it.
func MatchID(peers []Peer, machines []string, to string) []Peer {
	machine, rest, ref := splitAddress(peers, machines, to)
	id := ref
	if id == "" {
		id = strings.ToLower(rest)
	}
	if len(id) < 8 || strings.ContainsAny(id, " \t") {
		return nil
	}
	var out []Peer
	for _, p := range peers {
		if (machine == "" || p.Machine == machine) && RefMatch(p.ID, id) {
			out = append(out, p)
		}
	}
	return out
}

// Reachable is the peers an address can match from a sender: from a machine
// of your own, a session on a shared machine only by an address that names
// that machine, so a session there named (or with an id starting) like one
// of yours can't catch messages meant for it.
func Reachable(peers []Peer, machines []string, to string, fromShared bool) []Peer {
	if fromShared {
		return peers
	}
	if m, _, _ := splitAddress(peers, machines, to); m != "" {
		return peers
	}
	out := make([]Peer, 0, len(peers))
	for _, p := range peers {
		if !p.Shared {
			out = append(out, p)
		}
	}
	return out
}

// splitAddress takes an address apart: the machine (if it starts with a
// known one and a colon), the rest, and a trailing " [ref]" (lowercased).
func splitAddress(peers []Peer, machines []string, to string) (machine, rest, ref string) {
	rest = strings.TrimSpace(to)
	if m, r, ok := strings.Cut(rest, ":"); ok {
		known := slices.Clone(machines)
		for _, p := range peers {
			known = append(known, p.Machine)
		}
		for _, name := range known {
			if name != "" && strings.EqualFold(strings.TrimSpace(m), name) {
				machine, rest = name, strings.TrimSpace(r)
				break
			}
		}
	}
	if i := strings.LastIndex(rest, " ["); i > 0 && strings.HasSuffix(rest, "]") {
		ref, rest = strings.ToLower(rest[i+2:len(rest)-1]), strings.TrimSpace(rest[:i])
	} else if strings.HasPrefix(rest, "[") && strings.HasSuffix(rest, "]") {
		ref, rest = strings.ToLower(rest[1:len(rest)-1]), ""
	}
	return machine, rest, ref
}

// Match finds the peers an address names. An address is a session's name, or
// its id (the first 6 or more characters will do), either one optionally
// after "<machine>:" and optionally followed by " [<ref>]" as docket peers
// prints it. Names are compared without regard to case or surrounding
// space. When a name and an id both match, the address is ambiguous: a
// session named like another's id can't capture its messages.
func Match(peers []Peer, machines []string, to string) []Peer {
	machine, rest, ref := splitAddress(peers, machines, to)
	if rest == "" {
		if len(ref) >= 8 {
			return MatchID(peers, machines, to)
		}
		return nil
	}
	var byName, byID []Peer
	for _, p := range peers {
		if machine != "" && p.Machine != machine {
			continue
		}
		if ref != "" && !RefMatch(p.ID, ref) {
			continue
		}
		switch {
		case p.Name != "" && strings.EqualFold(strings.TrimSpace(p.Name), rest):
			byName = append(byName, p)
		case len(rest) >= 6 && RefMatch(p.ID, rest):
			byID = append(byID, p)
		}
	}
	return append(byName, byID...)
}

// unsorted is the server's project for items with none (store.Unsorted).
const unsorted = "unsorted"

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

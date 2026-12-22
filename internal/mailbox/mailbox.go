// Package mailbox holds answers on the agent's machine until a hook hands
// them to the right session.
//
//	mailbox/inbox/<session>/<delivery>.json    waiting to be delivered
//	mailbox/claimed/<session>/<delivery>.json  handed to the session
//
// Quiet deliveries are stored as <delivery>.q.json.
//
// Claiming is an atomic rename, so when a background waiter and a
// PostToolUse hook race for the same answer, exactly one delivers it.
package mailbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Delivery is one answer for one session.
type Delivery struct {
	ID        string `json:"id"`
	ItemID    string `json:"item_id"`
	SessionID string `json:"session_id"`
	Nonce     string `json:"nonce"`
	Text      string `json:"text"`
	// Quiet deliveries never wake an idle session: the waiter ignores them,
	// and the next hook that runs in the session hands them over.
	Quiet bool `json:"quiet,omitempty"`
	// When it was put (Claim reads it; Unclaim puts it back as it was, so it
	// has waited as long as it had).
	PutAt time.Time `json:"-"`
}

var safe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type Box struct{ Dir string }

func (b Box) inbox(sid string) string   { return filepath.Join(b.Dir, "inbox", sid) }
func (b Box) claimed(sid string) string { return filepath.Join(b.Dir, "claimed", sid) }

// lock holds a session's box while a delivery is put or claimed, so a claim
// can't land between Put's look for an earlier copy and its write (a
// delivery handed again would land twice).
func (b Box) lock(sid string) (unlock func()) {
	dir := filepath.Join(b.Dir, "locks")
	if os.MkdirAll(dir, 0o700) != nil {
		return func() {}
	}
	p := filepath.Join(dir, sid)
	// Until it holds the file at the path (each retry is a GC that removed
	// the one it waited on).
	for {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return func() {}
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX) != nil {
			f.Close()
			return func() {}
		}
		// GC removed the file while this waited for it: lock the new one.
		// (Anything else, it's held.)
		held, err1 := f.Stat()
		now, err2 := os.Stat(p)
		if err1 != nil || (err2 != nil && !os.IsNotExist(err2)) || (err2 == nil && os.SameFile(held, now)) {
			return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }
		}
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}
}

// Put stores a delivery for its session.
func (b Box) Put(d Delivery) error {
	if !safe.MatchString(d.SessionID) || !safe.MatchString(d.ID) {
		return fmt.Errorf("mailbox: unsafe session or delivery id")
	}
	if strings.TrimSpace(d.Text) == "" {
		return errors.New("mailbox: empty delivery")
	}
	defer b.lock(d.SessionID)()
	// Already delivered, quiet or not: a resend must not deliver twice.
	for _, n := range []string{d.ID + ".json", d.ID + ".q.json"} {
		if _, err := os.Stat(filepath.Join(b.claimed(d.SessionID), n)); err == nil {
			return nil
		}
	}
	dir := b.inbox(d.SessionID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	name := d.ID + ".json"
	if d.Quiet {
		name = d.ID + ".q.json"
	}
	// Already waiting (handed out again): it keeps the wait it had.
	var waiting time.Time
	for _, n := range []string{d.ID + ".json", d.ID + ".q.json"} {
		if info, err := os.Stat(filepath.Join(dir, n)); err == nil {
			waiting = info.ModTime()
		}
	}
	tmp := filepath.Join(dir, "."+d.ID+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if !waiting.IsZero() {
		os.Chtimes(tmp, waiting, waiting)
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		return err
	}
	// Waiting under its other name (handed again, quiet then loud or the
	// other way): this copy replaces it.
	other := d.ID + ".q.json"
	if d.Quiet {
		other = d.ID + ".json"
	}
	if err := os.Remove(filepath.Join(dir, other)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Pending reports whether a session has anything waiting.
// Sessions lists the sessions with an inbox.
func (b Box) Sessions() []string {
	ents, _ := os.ReadDir(filepath.Join(b.Dir, "inbox"))
	var out []string
	for _, e := range ents {
		if e.IsDir() && safe.MatchString(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

func (b Box) Pending(sid string) bool {
	if !safe.MatchString(sid) {
		return false
	}
	ents, _ := os.ReadDir(b.inbox(sid))
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") {
			return true
		}
	}
	return false
}

// PendingLoud reports whether a session has a delivery that should wake it.
func (b Box) PendingLoud(sid string) bool {
	if !safe.MatchString(sid) {
		return false
	}
	ents, _ := os.ReadDir(b.inbox(sid))
	for _, e := range ents {
		if n := e.Name(); strings.HasSuffix(n, ".json") && !strings.HasSuffix(n, ".q.json") {
			return true
		}
	}
	return false
}

// LoudWaiting reports how long the oldest delivery that should wake the
// session has been waiting (0 if there is none).
func (b Box) LoudWaiting(sid string) time.Duration {
	if !safe.MatchString(sid) {
		return 0
	}
	ents, _ := os.ReadDir(b.inbox(sid))
	var oldest time.Duration
	for _, e := range ents {
		n := e.Name()
		if !strings.HasSuffix(n, ".json") || strings.HasSuffix(n, ".q.json") {
			continue
		}
		if info, err := e.Info(); err == nil {
			if age := time.Since(info.ModTime()); age > oldest {
				oldest = age
			}
		}
	}
	return oldest
}

// Claim takes every waiting delivery for a session, oldest first.
func (b Box) Claim(sid string) ([]Delivery, error) {
	if !safe.MatchString(sid) {
		return nil, nil
	}
	if _, err := os.Stat(b.inbox(sid)); errors.Is(err, os.ErrNotExist) {
		return nil, nil // nothing ever put here (no lock file made for it)
	}
	defer b.lock(sid)()
	ents, err := os.ReadDir(b.inbox(sid))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var out []Delivery
	for _, n := range names {
		if err := os.MkdirAll(b.claimed(sid), 0o700); err != nil {
			return out, err
		}
		dst := filepath.Join(b.claimed(sid), n)
		if err := os.Rename(filepath.Join(b.inbox(sid), n), dst); err != nil {
			continue // someone else claimed it first
		}
		var putAt time.Time
		if info, err := os.Stat(dst); err == nil {
			putAt = info.ModTime()
		}
		// Its age (for GC) counts from now, not from when it was put.
		t := time.Now()
		os.Chtimes(dst, t, t)
		data, err := os.ReadFile(dst)
		if err != nil {
			continue
		}
		var d Delivery
		if json.Unmarshal(data, &d) == nil {
			d.PutAt = putAt
			out = append(out, d)
		}
	}
	return out, nil
}

// Unclaim puts claimed deliveries back, for when handing them over failed.
func (b Box) Unclaim(sid string, ds []Delivery) {
	if !safe.MatchString(sid) {
		return
	}
	defer b.lock(sid)()
	for _, d := range ds {
		if !safe.MatchString(d.ID) {
			continue
		}
		name := d.ID + ".json"
		if d.Quiet {
			name = d.ID + ".q.json"
		}
		os.MkdirAll(b.inbox(sid), 0o700)
		back := filepath.Join(b.inbox(sid), name)
		if os.Rename(filepath.Join(b.claimed(sid), name), back) == nil && !d.PutAt.IsZero() {
			os.Chtimes(back, d.PutAt, d.PutAt)
		}
	}
}

// Text joins deliveries into one message for the session.
func Text(ds []Delivery) string {
	var parts []string
	for _, d := range ds {
		parts = append(parts, d.Text)
	}
	return strings.Join(parts, "\n\n")
}

// Remember is how long a claimed delivery is remembered (as an empty file
// once GC has emptied it): a laptop's sync may hand one out again long
// after (its item closed and reopened), and Put must still know it.
const Remember = 180 * 24 * time.Hour

// GC empties claimed deliveries older than age, and deletes what's been
// remembered for Remember.
func (b Box) GC(age time.Duration) {
	root := filepath.Join(b.Dir, "claimed")
	sessions, _ := os.ReadDir(root)
	for _, s := range sessions {
		b.gcClaimed(s.Name(), age)
	}
	// A session's lock, once it has nothing left in the box.
	locks, _ := os.ReadDir(filepath.Join(b.Dir, "locks"))
	for _, l := range locks {
		if _, err := os.Stat(b.inbox(l.Name())); err == nil {
			continue
		}
		if _, err := os.Stat(b.claimed(l.Name())); err == nil {
			continue
		}
		if info, err := l.Info(); err == nil && time.Since(info.ModTime()) > age {
			b.dropLock(l.Name())
		}
	}
}

// dropLock removes a session's lock file, unless someone holds it (a locker
// that was waiting for it finds it gone, and locks a new one).
func (b Box) dropLock(sid string) {
	p := filepath.Join(b.Dir, "locks", sid)
	f, err := os.Open(p)
	if err != nil {
		return
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	if _, err := os.Stat(b.inbox(sid)); err == nil {
		return // put since
	}
	// Another GC removed it meanwhile, and the file there now is someone
	// else's.
	if held, err := f.Stat(); err != nil {
		return
	} else if now, err := os.Stat(p); err != nil || !os.SameFile(held, now) {
		return
	}
	os.Remove(p)
}

// gcClaimed is GC for one session's claimed deliveries, under its lock (a
// claim or an unclaim in progress sees its file whole).
func (b Box) gcClaimed(sid string, age time.Duration) {
	if !safe.MatchString(sid) {
		return
	}
	defer b.lock(sid)()
	dir := b.claimed(sid)
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		info, err := f.Info()
		if err != nil {
			continue
		}
		p := filepath.Join(dir, f.Name())
		switch {
		case info.Size() > 0 && time.Since(info.ModTime()) > age:
			os.Truncate(p, 0) // its text goes; that it was delivered stays
		case info.Size() == 0 && time.Since(info.ModTime()) > Remember:
			os.Remove(p)
		}
	}
	os.Remove(dir) // only succeeds when empty
}

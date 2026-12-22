// Package pushack keeps what a laptop (a push machine) received from the
// server's syncs, to acknowledge it in the next sync: the server hands out
// again what a laptop never acknowledges (a sync reply lost on its way). It
// also remembers which starts ran here, so a start handed out twice runs
// once.
package pushack

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"

	"github.com/blobspire/docket/internal/config"
)

// Keep is how long an acknowledgement waits for a server that records it
// (an older server never does), and how long a start is remembered as run.
const Keep = 7 * 24 * time.Hour

// KeepGot is how long a delivery is remembered as received here, past the
// week the mailbox keeps its claimed copy's text: one handed out again
// within it (its item closed and reopened since, say) lands once. (The
// mailbox also remembers a claimed delivery as long, in case this file is
// lost.)
const KeepGot = 180 * 24 * time.Hour

// State is ~/.docket/state/acks.json: ids, each with when it was received.
type State struct {
	Deliveries map[string]int64 `json:"deliveries,omitempty"` // received, not yet acknowledged
	Starts     map[string]int64 `json:"starts,omitempty"`     // received, not yet acknowledged
	Ran        map[string]int64 `json:"ran,omitempty"`        // starts run here
	Got        map[string]int64 `json:"got,omitempty"`        // deliveries put in the mailbox here
}

func path() string { return filepath.Join(config.Home(), "state", "acks.json") }

// Load reads the state (empty if there's none).
func Load() State {
	var s State
	if b, err := os.ReadFile(path()); err == nil {
		json.Unmarshal(b, &s)
	}
	return s
}

// Pending lists the acknowledgements still to send, in order.
func (s State) Pending() (deliveries, starts []string) {
	return keys(s.Deliveries), keys(s.Starts)
}

func keys(m map[string]int64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Update changes the state under a lock (overlapping syncs).
func Update(f func(*State)) error {
	p := path()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(p+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	locked := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			locked = true
			break
		}
	}
	if !locked {
		return errors.New("another docket sync holds the acknowledgements")
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	s := Load()
	for _, m := range []*map[string]int64{&s.Deliveries, &s.Starts, &s.Ran, &s.Got} {
		if *m == nil {
			*m = map[string]int64{}
		}
	}
	f(&s)
	prune(time.Now().Add(-Keep).Unix(), s.Deliveries, s.Starts, s.Ran)
	prune(time.Now().Add(-KeepGot).Unix(), s.Got)
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Received records deliveries that reached the mailbox (to acknowledge, and
// to know again).
func Received(deliveries []string) error {
	if len(deliveries) == 0 {
		return nil
	}
	now := time.Now().Unix()
	return Update(func(s *State) {
		for _, id := range deliveries {
			s.Deliveries[id] = now
			if _, ok := s.Got[id]; !ok {
				s.Got[id] = now
			}
		}
	})
}

// Has reports that this delivery reached the mailbox here before.
func (s State) Has(id string) bool {
	_, ok := s.Got[id]
	return ok
}

// ClaimStart records that start id was received, and reports whether this
// call should run it: not if it ran here before (it was handed out again),
// nor if the state can't be written (it's left unacknowledged, so the
// server hands it out again).
func ClaimStart(id string) bool {
	run := false
	now := time.Now().Unix()
	err := Update(func(s *State) {
		if _, ran := s.Ran[id]; !ran {
			s.Ran[id], run = now, true
		}
		s.Starts[id] = now
	})
	return err == nil && run
}

// Sent forgets acknowledgements the server recorded.
func Sent(deliveries, starts []string) error {
	if len(deliveries)+len(starts) == 0 {
		return nil
	}
	return Update(func(s *State) {
		for _, id := range deliveries {
			delete(s.Deliveries, id)
		}
		for _, id := range starts {
			delete(s.Starts, id)
		}
	})
}

// prune drops entries older than cut.
func prune(cut int64, ms ...map[string]int64) {
	for _, m := range ms {
		for k, at := range m {
			if at < cut {
				delete(m, k)
			}
		}
	}
}

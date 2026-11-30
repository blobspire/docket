package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// A random life of a few helpers on two machines, checked against the truth
// (kept here, not read from docket): which session really read each
// question, and which sessions are really up. Starts, stops and messages
// fail, or work and then lose the connection; a machine goes out of reach;
// its events come late; sessions end, or are busy when docket would stop
// them. An independent reviewer wrote it. (Helpers' ids are random, so a
// seed doesn't replay the same life: a failure prints its story.)
type simSess struct {
	run, sid, machine, helper string
	alive, reported, lost     bool     // lost: can't be resumed (docket doesn't know its folder)
	turn                      bool     // it has something to do
	box                       []string // unread delivery ids
}
type simEvent struct {
	at  int
	do  func()
	who string
}
type sim struct {
	t       *testing.T
	e       *env
	rng     *rand.Rand
	now     int // seconds
	maxLag  int
	sess    map[string]*simSess // by run
	queue   map[string][]simEvent
	epoch   map[string]int             // question -> times the human tried again
	dEpoch  map[string]int             // delivery -> its question's epoch
	read    map[string]map[string]bool // "question/epoch" -> runs that really read it
	ever    map[string]map[string]bool // question -> runs that ever really read it
	seen    map[string]bool            // deliveries already handed over
	down    bool                       // lab is out of reach
	calm    bool                       // everything works now
	resumed []string                   // deliveries that have resumed a session
	n       int
	bad     []string
	log     []string
}

func (s *sim) note(f string, a ...any) {
	s.log = append(s.log, fmt.Sprintf("%6ds ", s.now)+fmt.Sprintf(f, a...))
}
func (s *sim) fail(f string, a ...any) {
	s.bad = append(s.bad, fmt.Sprintf(f, a...))
	s.note("BAD "+f, a...)
}

func (s *sim) reads(q string, ep int, x *simSess) {
	k := fmt.Sprintf("%s/%d", q, ep)
	if s.read[k] == nil {
		s.read[k] = map[string]bool{}
	}
	if s.ever[q] == nil {
		s.ever[q] = map[string]bool{}
	}
	s.read[k][x.run], s.ever[q][x.run] = true, true
	s.note("%s really reads %s (ask %d)", x.run, q, ep)
	if len(s.read[k]) > 1 {
		s.fail("TWO AGENTS: %s (ask %d) read by %v", q, ep, keysOf(s.read[k]))
	}
}
func keysOf(m map[string]bool) (out []string) {
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return
}

// emit queues a session's event; a machine's events arrive in order, late.
func (s *sim) emit(x *simSess, r record.Record) {
	at := s.now
	r.SessionID, r.Cwd = x.sid, "/w"
	if x.lost {
		r.Cwd = ""
	}
	r.Env = map[string]string{"DOCKET_HELP": x.helper, "DOCKET_RUN": x.run}
	run := x.run
	s.queue[x.machine] = append(s.queue[x.machine], simEvent{at: s.now + s.rng.Intn(s.maxLag+1), who: r.Event, do: func() {
		s.n++
		r.V, r.ID, r.Machine = 1, fmt.Sprintf("01SIM%021d", s.n), x.machine
		r.TS = time.Now().Add(-time.Duration(s.now-at) * time.Second).UTC().Format(time.RFC3339Nano)
		b, _ := json.Marshal(r)
		before := map[string]string{}
		for _, q := range s.questions() {
			before[q.ID] = q.Status
		}
		s.e.s.st.IngestBatch(x.machine, []store.RawEvent{{ID: r.ID, TS: r.TS, Event: r.Event, SessionID: r.SessionID, Body: b}}, "")
		if _, err := ingest.ProcessWith(s.e.s.st, 50, ingest.Options{}); err != nil {
			s.fail("ingest: %v", err)
		}
		for _, q := range s.questions() {
			if q.Status == store.AskAnswered && before[q.ID] != store.AskAnswered && !s.ever[q.ID][run] {
				s.fail("WRONG CREDIT: %s answered by %s, which never read it", q.ID, run)
			}
		}
		s.note("docket hears %s from %s", r.Event, run)
	}})
}
func (s *sim) questions() (out []store.Talk) {
	for _, it := range []string{"dk-sim00001", "dk-sim00002"} {
		talk, _ := s.e.s.st.TalkOn(it)
		for _, q := range talk {
			if q.Who == "you" {
				out = append(out, q)
			}
		}
	}
	return
}
func (s *sim) flush(all bool) {
	for _, m := range []string{"box", "lab"} {
		for len(s.queue[m]) > 0 && (all || s.queue[m][0].at <= s.now && !(s.down && m == "lab")) {
			ev := s.queue[m][0]
			s.queue[m] = s.queue[m][1:]
			ev.do()
		}
	}
}
func (s *sim) pass(sec int) {
	for sec > 0 {
		d := min(sec, 60)
		sec -= d
		s.now += d
		ageAll(s.e, d)
		s.flush(false)
		s.e.s.followTick(s.e.ctx)
		s.deliver()
		s.e.s.helpTick(s.e.ctx)
	}
}
func (s *sim) live() (out []*simSess) {
	for _, x := range s.sess {
		if x.alive {
			out = append(out, x)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].run < out[j].run })
	return
}
func (s *sim) start(m, run, helper string) {
	x := &simSess{run: run, sid: "sid-" + run, machine: m, helper: helper, alive: true, turn: true, lost: s.rng.Intn(2) == 0}
	s.sess[run] = x
	s.note("%s starts on %s", run, m)
	for _, q := range s.questions() {
		if q.Run == run {
			s.reads(q.ID, s.epoch[q.ID], x)
		}
	}
}
func (s *sim) takeMail(x *simSess) {
	for _, id := range x.box {
		d, _ := s.e.s.st.GetDelivery(id)
		if d.TalkID != "" {
			s.reads(d.TalkID, s.dEpoch[id], x)
		}
		p, _ := json.Marshal(map[string]string{"nonce": d.Nonce})
		s.emit(x, record.Record{Event: "docket.receipt", Payload: p})
	}
	x.box = nil
}

// deliver does what deliverOne does, with these sessions.
func (s *sim) deliver() {
	st := s.e.s.st
	due, _ := st.DueDeliveries()
	sent, _ := st.Deliveries("sent")
	for _, d := range sent {
		if time.Since(time.Unix(d.SentAt, 0)) > unconfirmedAfter && d.Attempts < 4 {
			due = append(due, d)
		}
	}
	for _, d := range due {
		if _, ok := s.dEpoch[d.ID]; !ok {
			s.dEpoch[d.ID] = s.epoch[d.TalkID]
		}
		var x *simSess
		for _, y := range s.sess {
			if y.sid == d.SessionID {
				x = y
			}
		}
		if x == nil {
			continue
		}
		sess, _, _ := st.GetSession(d.SessionID)
		if why := s.e.s.movedOn(sess); why != "" {
			st.DeliveryDropped(d.ID, why)
			continue
		}
		if d.LiveOnly && sess.State == "ended" {
			st.DeliveryDropped(d.ID, "the session isn't running")
			continue
		}
		if !st.DeliveryTrying(d.ID) {
			continue
		}
		if s.down && x.machine == "lab" {
			st.DeliveryFailed(d.ID, "ssh: connect to host lab port 22: Operation timed out", false)
			continue
		}
		lost := x.machine == "lab" && !s.calm && s.rng.Intn(6) == 0 // it works, but docket doesn't hear
		if sess.State == "ended" {
			if x.alive && d.Attempts > 0 && slices.Contains(s.resumed, d.ID) {
				st.DeliverySent(d.ID, "resume") // (the try docket didn't hear about)
				continue
			}
			if x.alive {
				st.DeliveryFailed(d.ID, "a tmux session named "+x.run+" is already running", true)
				continue
			}
			if x.lost {
				st.DeliveryFailed(d.ID, "the session has ended and its folder is unknown", true)
				continue
			}
			x.alive, x.turn = true, true
			s.note("%s is resumed with %s", x.run, d.TalkID)
			if !s.seen[d.ID] && d.TalkID != "" {
				s.reads(d.TalkID, s.dEpoch[d.ID], x)
			}
			s.seen[d.ID] = true
			s.emit(x, record.Record{Event: "SessionStart"})
			p, _ := json.Marshal(map[string]string{"prompt": d.Text})
			s.emit(x, record.Record{Event: "UserPromptSubmit", Payload: p})
			s.resumed = append(s.resumed, d.ID)
			if lost {
				st.DeliveryFailed(d.ID, "Connection to lab closed by remote host.", false)
			} else {
				st.DeliverySent(d.ID, "resume")
				st.PatchSession(d.SessionID, store.SessionPatch{State: store.Str("busy")})
			}
			s.takeMail(x)
			continue
		}
		if !s.seen[d.ID] {
			x.box = append(x.box, d.ID)
			s.seen[d.ID] = true
		}
		if lost {
			st.DeliveryFailed(d.ID, "Connection to lab closed by remote host.", false)
			continue
		}
		st.DeliverySent(d.ID, "mailbox")
	}
}

func runSim(t *testing.T, seed int64, steps, maxLag int) *sim {
	e := newEnv(t, askCfg+"[ask]\nmax_running = 2\n")
	s := &sim{t: t, e: e, rng: rand.New(rand.NewSource(seed)), maxLag: maxLag, sess: map[string]*simSess{}, queue: map[string][]simEvent{},
		epoch: map[string]int{}, dEpoch: map[string]int{}, read: map[string]map[string]bool{}, ever: map[string]map[string]bool{}, seen: map[string]bool{}}
	st := e.s.st
	st.SetDir("lab", "/lab/site", "site")
	st.SetDir("box", "/srv/site", "site")
	for i, m := range []string{"lab", "box"} {
		st.UpsertItem(store.Item{ID: fmt.Sprintf("dk-sim0000%d", i+1), Kind: "issue", Source: "cli", Title: "x", Project: "site", Machine: m})
	}
	e.s.startFn = func(_ context.Context, m Machine, _ string, args []string) error {
		run, helper := args[3], args[7]
		switch k := s.rng.Intn(10); {
		case s.down && m.Name == "lab":
			return &remoteError{msg: "ssh: connect to host lab port 22: Operation timed out", noConn: true}
		case s.calm || k < 7:
			s.start(m.Name, run, helper)
			return nil
		case k == 7:
			s.note("%s is refused on %s", run, m.Name)
			return &remoteError{msg: "docket: folder doesn't exist", refused: true}
		case k == 8 && m.Mode == "pull":
			s.start(m.Name, run, helper)
			return &remoteError{msg: "Connection to lab closed by remote host."}
		case m.Mode == "pull":
			s.note("%s is lost before it starts on %s", run, m.Name)
			return &remoteError{msg: "Connection to lab closed by remote host."}
		}
		return errors.New("docket: tmux: exit status 1")
	}
	e.s.stopFn = func(m Machine, name, ifIdle string) (bool, error) {
		if s.down && m.Name == "lab" || !s.calm && s.rng.Intn(5) == 0 {
			return false, errors.New("ssh: connect to host lab port 22: Connection refused")
		}
		x := s.sess[name]
		if x == nil || !x.alive {
			return false, nil
		}
		if ifIdle != "" && (len(x.box) > 0 || !s.calm && s.rng.Intn(3) == 0) {
			s.note("%s is busy, so it isn't stopped", name)
			return true, nil
		}
		s.note("docket stops %s (only if idle: %v; unread mail: %d)", name, ifIdle != "", len(x.box))
		x.alive = false
		s.emit(x, record.Record{Event: "SessionEnd"})
		return false, nil
	}
	asked := 0
	for i := 0; i < steps; i++ {
		item := fmt.Sprintf("dk-sim0000%d", 1+s.rng.Intn(2))
		live := s.live()
		var x *simSess
		if len(live) > 0 {
			x = live[s.rng.Intn(len(live))]
		}
		switch k := s.rng.Intn(20); {
		case k < 2 && asked < 12:
			hs, _ := st.HelpersOn(item)
			to := askNew
			if len(hs) > 0 && (len(hs) > 1 || s.rng.Intn(3) > 0) {
				to = hs[s.rng.Intn(len(hs))].ID
			}
			asked++
			err := e.s.Decide(item, Action{Kind: "ask", Text: fmt.Sprintf("question %d", asked), To: to})
			s.note("human asks question %d of %s: %v", asked, to, err)
		case k == 2:
			for _, q := range s.questions() {
				if q.Status == store.AskFailed {
					if e.s.Decide(q.ItemID, Action{Kind: "ask-retry", To: q.ID}) == nil {
						s.epoch[q.ID]++
						s.note("human presses Try again on %s", q.ID)
					}
					break
				}
			}
		case k < 7:
			e.s.helpTick(e.ctx)
		case k < 10:
			e.s.followTick(e.ctx)
		case k < 13:
			s.deliver()
		case k < 15 && x != nil && !x.reported:
			x.reported = true
			s.emit(x, record.Record{Event: "SessionStart"})
			s.emit(x, record.Record{Event: "UserPromptSubmit"})
		case k < 16 && x != nil && x.reported:
			s.takeMail(x)
		case k < 17 && x != nil && x.reported:
			item := ""
			if h, ok, _ := st.GetHelper(x.helper); ok {
				item = h.ItemID
			}
			p, _ := json.Marshal(map[string]any{"item_id": item, "text": "answer from " + x.run})
			s.emit(x, record.Record{Event: "cli.add", Payload: p})
			s.emit(x, record.Record{Event: "Stop"})
		case k == 18 && s.rng.Intn(3) == 0:
			s.down = !s.down
			s.note("lab is out of reach: %v", s.down)
			if s.down {
				st.MachineError("lab", "ssh: connect to host lab port 22: Operation timed out")
			} else {
				st.MachineSeen("lab")
			}
			if s.down && s.rng.Intn(2) == 0 {
				s.pass(60 * s.rng.Intn(120))
			}
		case k == 17 && x != nil && x.reported:
			x.alive = false
			s.note("%s ends by itself", x.run)
			s.emit(x, record.Record{Event: "SessionEnd"})
		default:
			s.pass(5 + s.rng.Intn(240))
		}
		if s.rng.Intn(3) == 0 {
			s.pass(s.rng.Intn(30))
		}
	}
	// Everything calms down: machines work, events arrive, agents end their
	// turns. Nothing may be left hanging.
	s.calm, s.down = true, false
	st.MachineSeen("lab")
	for day := 0; day < 12; day++ {
		for i := 0; i < 24; i++ {
			s.flush(true)
			for _, x := range s.live() {
				if !x.reported {
					x.reported = true
					s.emit(x, record.Record{Event: "SessionStart"})
				}
				if len(x.box) > 0 || x.turn { // else it's just sitting there
					s.takeMail(x)
					s.emit(x, record.Record{Event: "Stop"})
					x.turn = false
				}
			}
			s.flush(true)
			e.s.followTick(e.ctx)
			s.deliver()
			s.flush(true)
			e.s.helpTick(e.ctx)
			if i%6 == 0 {
				s.now += 3600 * 5
				ageAll(e, 3600*5)
			} else {
				s.now += 1200
				ageAll(e, 1200)
			}
			e.s.helpTick(e.ctx)
		}
	}
	for _, q := range s.questions() {
		if q.Status == store.AskWaiting || q.Status == store.AskSent {
			s.fail("NEVER ENDS: %s is %s (had %q) after 12 calm days", q.ID, q.Status, q.Had)
		}
	}
	for _, x := range s.live() {
		r, ok := st.GetRun(x.run)
		s.fail("NEVER STOPPED: %s is up after 12 calm days; docket's record: %v %q", x.run, ok, r.State)
	}
	return s
}

func TestHelpersOverRandomLives(t *testing.T) {
	lives := 2 // slow with -race; DOCKET_SIM_LIVES=100 for a real run
	if n, err := strconv.Atoi(os.Getenv("DOCKET_SIM_LIVES")); err == nil {
		lives = n
	}
	for name, lag := range map[string]int{"events-within-2-min": 120, "events-within-10-min": 600, "events-up-to-40-min-late": 2400} {
		t.Run(name, func(t *testing.T) {
			reads, bad := 0, 0
			for i := range lives {
				s := runSim(t, int64(i+1), 160, lag)
				s.e.s.Close()
				reads += len(s.read)
				if len(s.bad) > 0 {
					if bad++; bad == 1 {
						t.Errorf("%s\n%s", strings.Join(s.bad, "\n"), strings.Join(s.log, "\n"))
					} else {
						t.Log(strings.Join(s.bad, "\n"))
					}
				}
			}
			t.Logf("%d of %d lives broke a promise (%d questions were really read)", bad, lives, reads)
			if bad > 1 {
				t.Errorf("%d lives broke a promise", bad)
			}
		})
	}
}

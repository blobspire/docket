package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/blobspire/docket/internal/agentctx"
	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/mailbox"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/spool"
	"github.com/blobspire/docket/internal/store"
)

const exportBudget = "4000000"

// What one call to a machine may print: plenty for an export page or an
// evidence file, and a bound on what a machine (above all a shared one) can
// make the server hold in memory.
const (
	maxRemoteOutput = 256 << 20
	maxSharedOutput = 16 << 20
)

// capped collects a command's output up to max bytes; past that it stops
// the command.
type capped struct {
	buf    bytes.Buffer
	max    int
	over   bool
	cancel func()
}

func (c *capped) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.max {
		c.over = true
		if c.cancel != nil {
			c.cancel()
		}
		return 0, errors.New("output too large")
	}
	return c.buf.Write(p)
}

func (c *capped) Bytes() []byte  { return c.buf.Bytes() }
func (c *capped) String() string { return c.buf.String() }

// remote runs `docket <args>` on a machine: directly for the server's own
// machine, over the system ssh (so ~/.ssh/config, VPN routes and keys all
// apply) for pull machines.
func (s *Server) remote(ctx context.Context, m Machine, stdin io.Reader, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var cmd *exec.Cmd
	switch m.Mode {
	case "local":
		if stdin == nil {
			stdin = strings.NewReader("")
		}
		return localRun(stdin, args...)
	case "pull":
		quoted := make([]string, len(args))
		for i, a := range args {
			quoted[i] = shellQuote(a)
		}
		// The docket path is left unquoted so a leading ~ expands remotely.
		// No agent or port forwarding: the machine at the other end must not
		// be able to use the server's keys or reach back through the link.
		cmd = exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=10",
			"-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes",
			m.SSH, m.Docket+" "+strings.Join(quoted, " "))
	default:
		return nil, fmt.Errorf("machine %s is a %s machine; the server can't reach it", m.Name, m.Mode)
	}
	cmd.Stdin = stdin
	out, errb := &capped{max: maxRemoteOutput, cancel: cancel}, &capped{max: 1 << 20}
	if m.Shared {
		out.max = maxSharedOutput
	}
	cmd.Stdout, cmd.Stderr = out, errb
	if err := cmd.Run(); err != nil {
		if out.over {
			return nil, fmt.Errorf("%s sent more than %d MB", m.Name, out.max>>20)
		}
		msg := strings.TrimSpace(errb.String())
		lines := strings.Split(msg, "\n")
		last := strings.TrimSpace(lines[len(lines)-1])
		if msg == "" {
			msg = err.Error()
		}
		exit := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exit = ee.ExitCode()
		}
		return out.Bytes(), &remoteError{clipEnd(msg), exit > 0 && exit != 255, exit == 255 && noConnRE.MatchString(last)}
	}
	return out.Bytes(), nil
}

// remoteError is a command that failed on another machine. Either it ran
// there and said it failed (refused), or ssh never connected (noConn), or
// neither is certain: a connection lost partway could be after the command
// worked. (ssh's own failures exit with 255.)
type remoteError struct {
	msg             string
	refused, noConn bool
}

func (e *remoteError) Error() string { return e.msg }

// noConnRE matches ssh not connecting, as the last thing it says: what comes
// before could be from a shell that did start there. (So could a refused key,
// from a git command in its startup files: that doesn't count.)
var noConnRE = regexp.MustCompile(`^(ssh: (connect to host|Could not resolve hostname) |kex_exchange_identification: |Connection timed out during banner exchange)`)

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func clipErr(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// clipEnd is clipErr, but keeps the end. A command says what went wrong last,
// after anything its shell printed.
func clipEnd(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[len(s)-300:]
		for s != "" && !utf8.RuneStart(s[0]) {
			s = s[1:]
		}
		s = "…" + s
	}
	return s
}

// parseExport splits `docket spool export` output into records and trailer.
func parseExport(r io.Reader) ([]store.RawEvent, spool.Trailer, error) {
	var evs []store.RawEvent
	var tr spool.Trailer
	gotTrailer := false
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var head struct {
			ID        string  `json:"id"`
			TS        string  `json:"ts"`
			Event     string  `json:"event"`
			SessionID string  `json:"session_id"`
			Cursor    *string `json:"_cursor"`
			More      bool    `json:"_more"`
		}
		if err := json.Unmarshal(line, &head); err != nil {
			continue
		}
		if head.Cursor != nil {
			tr = spool.Trailer{Cursor: *head.Cursor, More: head.More}
			gotTrailer = true
			continue
		}
		if head.ID == "" {
			continue
		}
		evs = append(evs, store.RawEvent{ID: head.ID, TS: head.TS, Event: head.Event, SessionID: head.SessionID, Body: append([]byte(nil), line...)})
	}
	if err := sc.Err(); err != nil {
		return nil, tr, err
	}
	if !gotTrailer {
		return nil, tr, errors.New("export ended without a trailer (truncated?)")
	}
	return evs, tr, nil
}

// pull collects everything new from a local or pull machine.
func (s *Server) pull(ctx context.Context, m Machine) error {
	cur, err := s.st.Cursor(m.Name)
	if err != nil {
		return err
	}
	pages := 100
	if m.Shared {
		// What one pull takes from a shared machine; the rest waits for the
		// next, and none is taken while docket is still working through a
		// backlog from it.
		pages = 10
	}
	for page := 0; page < pages; page++ {
		if m.Shared && s.st.UnprocessedOn(m.Name) >= maxSharedBacklog {
			break
		}
		out, err := s.remote(ctx, m, nil, "spool", "export", "--cursor", cur, "--max", exportBudget)
		if err != nil {
			s.st.MachineError(m.Name, err.Error())
			return err
		}
		evs, tr, err := parseExport(bytes.NewReader(out))
		if err != nil {
			s.st.MachineError(m.Name, err.Error())
			return err
		}
		if m.Shared && len(evs) > maxSharedPage {
			s.log.Printf("%s: an export page of %d records; taking the first %d", m.Name, len(evs), maxSharedPage)
			evs = evs[:maxSharedPage]
		}
		n, err := s.st.IngestBatch(m.Name, evs, tr.Cursor)
		if err != nil {
			return err
		}
		if n > 0 {
			s.kickProcess()
		}
		if tr.Cursor != "" && tr.Cursor != cur {
			if _, err := s.remote(ctx, m, nil, "spool", "ack", tr.Cursor); err != nil {
				s.log.Printf("%s: ack: %v", m.Name, err)
			}
		}
		cur = tr.Cursor
		if !tr.More {
			break
		}
	}
	if out, err := s.remote(ctx, m, nil, "sessions", "--json"); err == nil {
		s.applySessions(m.Name, out)
	} else {
		s.log.Printf("%s: sessions: %v", m.Name, err)
	}
	s.fetchBlobs(ctx, m)
	s.collectHealth(ctx, m)
	s.syncContext(ctx, m)
	return nil
}

// applySessions merges a machine's live-session registry into the store.
// Bounds on what the server takes from a shared machine: evidence a day,
// records an export page (a real page of hook records holds a few
// thousand), and the backlog of its records still to process before it
// pulls more.
const (
	maxSharedBlobsDay = 1 << 30
	maxSharedPage     = 20000
	maxSharedBacklog  = 50000
)

func (s *Server) applySessions(machine string, data []byte) {
	var live []sessions.Live
	if json.Unmarshal(data, &live) != nil {
		return
	}
	seen := map[string]bool{}
	if m, _ := s.cfg.Machine(machine); m.Shared && len(live) > ingest.MaxSharedSessions {
		live = live[:ingest.MaxSharedSessions] // more than anyone runs: the rest is noise
	}
	for _, l := range live {
		// A registry lists ids its machine wrote: a malformed one, or one
		// docket knows on another machine, isn't moved here.
		if !store.SessionIDOK(l.ID) {
			continue
		}
		if owner := s.st.SessionMachine(l.ID); owner != "" && owner != machine {
			continue
		}
		seen[l.ID] = true
		prev, _, _ := s.st.GetSession(l.ID)
		patch := store.SessionPatch{Machine: store.Str(machine), Cwd: store.Str(l.Cwd), Name: store.Str(l.Name),
			PID: store.Int(int64(l.PID)), Kind: store.Str(l.Kind)}
		if record.AgentOK(l.Agent) {
			patch.Agent = store.Str(l.Agent)
		}
		if l.Agent == "codex" || l.Agent == "opencode" {
			patch.HasPlugin = store.Bool(true) // docket's hooks, or OpenCode's service, take its deliveries
		}
		state := l.Status
		if state == "" {
			// The registry didn't say: keep what the session's hooks reported
			// (a notification may have marked it waiting).
			state = firstNonEmptyStr(prev.State, "idle")
			if state == "ended" {
				state = "idle"
			}
		} else {
			patch.WaitingFor = store.Str(l.Waiting)
		}
		patch.State = store.Str(state)
		// Claude Code stamps the registry file when the status changes, so
		// its updated time is when the wait began, even if docket only
		// noticed later.
		since := time.Now().Unix()
		if u := l.Updated / 1000; l.Status == "waiting" && u > 0 && u < since && since-u < 30*86400 {
			since = u
		}
		switch {
		case state == "waiting" && (prev.WaitingSince == 0 || since < prev.WaitingSince):
			patch.WaitingSince = store.Int(since)
		case state != "waiting" && prev.WaitingSince != 0:
			patch.WaitingSince = store.Int(0)
		}
		if l.Tmux != "" {
			patch.Tmux = store.Str(sessions.PaneOf(l.Tmux))
		}
		if l.BridgeID != "" {
			patch.BridgeID = store.Str(l.BridgeID)
		}
		if prev, ok, _ := s.st.GetSession(l.ID); !ok || prev.LastEventAt == 0 {
			patch.LastEventAt = store.Int(time.Now().Unix())
		}
		if err := s.st.PatchSession(l.ID, patch); err != nil {
			s.log.Printf("%s: session %s: %v", machine, short(l.ID), err)
		}
	}
	// Sessions of this machine that the registry no longer lists have exited.
	known, err := s.st.SessionsOn(machine, false, 5000)
	if err != nil {
		s.log.Printf("%s: sessions: %v", machine, err)
	}
	for _, k := range known {
		if k.Machine == machine && !seen[k.ID] && time.Since(time.Unix(k.LastEventAt, 0)) > 2*time.Minute {
			s.st.PatchSession(k.ID, store.SessionPatch{State: store.Str("ended"), EndedAt: store.Int(time.Now().Unix())})
		}
	}
	if m, _ := s.cfg.Machine(machine); m.Shared {
		s.st.PruneSessions(machine, 4*ingest.MaxSharedSessions) // a bounded history, as its hooks get
	}
	s.st.Bump()
}

func (s *Server) blobPath(sha string) string { return filepath.Join(s.cfg.DataDir, "blobs", sha) }

// fetchBlobs copies evidence files the server hasn't got yet.
func (s *Server) fetchBlobs(ctx context.Context, m Machine) {
	missing, err := s.st.MissingBlobs(m.Name)
	if err != nil {
		return
	}
	day := "blobbytes:" + m.Name + ":" + time.Now().Format("2006-01-02")
	for n, sha := range missing {
		// A shared machine's files: a few a pull, and a daily total, so it
		// can't fill the server's disk.
		got, _ := strconv.ParseInt(s.st.Get(day), 10, 64)
		if m.Shared && (n >= 5 || got >= maxSharedBlobsDay) {
			break
		}
		data, err := s.remote(ctx, m, nil, "spool", "blob", sha)
		if err != nil && m.Shared {
			// A failed fetch costs what it sent; one too big costs the most a
			// call may send, and is gone.
			cost := int64(len(data))
			if strings.Contains(err.Error(), "sent more than") {
				cost = maxSharedOutput
				s.st.BlobGone(m.Name, sha)
			}
			got += cost
			s.st.Set(day, strconv.FormatInt(got, 10))
		}
		if err != nil {
			s.log.Printf("%s: blob %s: %v", m.Name, sha[:12], err)
			// Gone for good: asking again every pull only repeats this.
			if strings.Contains(err.Error(), "no such file or directory") {
				s.st.BlobGone(m.Name, sha)
			}
			continue
		}
		if err := s.saveBlob(sha, bytes.NewReader(data)); err != nil {
			s.log.Printf("%s: blob %s: %v", m.Name, sha[:12], err)
		}
		s.st.Set(day, strconv.FormatInt(got+int64(len(data)), 10))
	}
}

// saveBlob stores a blob after checking its hash.
func (s *Server) saveBlob(sha string, r io.Reader) error {
	if len(sha) != 64 || strings.Trim(sha, "0123456789abcdef") != "" {
		return errors.New("bad blob hash")
	}
	dir := filepath.Join(s.cfg.DataDir, "blobs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".in-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), r); err != nil {
		tmp.Close()
		return err
	}
	tmp.Close()
	if got := hex.EncodeToString(h.Sum(nil)); got != sha {
		return fmt.Errorf("blob hash mismatch (got %s)", got[:12])
	}
	if err := os.Rename(tmp.Name(), s.blobPath(sha)); err != nil {
		return err
	}
	return s.st.BlobFetched(sha)
}

// ---- push machines --------------------------------------------------------

// SyncReply is what the server returns to `docket sync`.
type SyncReply struct {
	Cursor     string             `json:"cursor"`
	Deliveries []mailbox.Delivery `json:"deliveries"`
	WantBlobs  []string           `json:"want_blobs"`
	Rules      *string            `json:"rules,omitempty"`      // new ~/.docket/rules.md, when it changed
	Context    *string            `json:"context,omitempty"`    // new ~/.docket/context.json, when it changed
	Starts     []StartCmd         `json:"starts,omitempty"`     // sessions to start (or stop) there, for ideas
	RemotesOK  bool               `json:"remotes_ok,omitempty"` // the server recorded the _remotes it was sent
	AcksOK     bool               `json:"acks_ok,omitempty"`    // the server recorded the _acks it was sent
}

// StartCmd asks a push machine to start (or stop) a session docket can't
// start itself. The machine reports a start's result in a session.started
// record.
type StartCmd struct {
	ID     string   `json:"id"`
	Op     string   `json:"op"` // start | stop
	Name   string   `json:"name"`
	Cwd    string   `json:"cwd,omitempty"`
	Idea   string   `json:"idea,omitempty"`
	Prompt string   `json:"prompt,omitempty"`
	Args   []string `json:"args,omitempty"`
}

// Hashes is what a laptop already has: the hashes of its rules.md and
// context.json ("-": an older client that doesn't report them), and its
// acknowledgements of what earlier syncs handed it (nil: an older client
// that sends none).
type Hashes struct {
	Rules, Context string
	Acks           *Acks
}

// Acks are the deliveries and starts a laptop received.
type Acks struct {
	Deliveries []string `json:"deliveries"`
	Starts     []string `json:"starts"`
}

// Receive ingests a push machine's export (read from r) and its session
// registry, and hands back the answers waiting for its sessions.
func (s *Server) Receive(machine string, r io.Reader, sessionsJSON []byte, have Hashes) (SyncReply, error) {
	m, ok := s.cfg.Machine(machine)
	if !ok || m.Mode != "push" {
		return SyncReply{}, fmt.Errorf("machine %q isn't configured with mode = \"push\"", machine)
	}
	began := time.Now().Unix()
	evs, tr, err := parseExport(r)
	if err != nil {
		return SyncReply{}, err
	}
	if _, err := s.st.IngestBatch(machine, evs, tr.Cursor); err != nil {
		return SyncReply{}, err
	}
	if len(sessionsJSON) > 0 {
		s.applySessions(machine, sessionsJSON)
	}
	reply := SyncReply{Cursor: tr.Cursor}
	acks := have.Acks != nil // a laptop that acknowledges what it receives
	if acks {
		if err := s.st.Acked(machine, have.Acks.Deliveries, have.Acks.Starts); err != nil {
			return reply, err
		}
		reply.AcksOK = true
		// Its last page: every acknowledgement and record it had is in, so
		// what an earlier sync handed it and it doesn't have goes out again.
		if !tr.More {
			if _, _, err := s.st.Rehand(machine, began); err != nil {
				s.log.Printf("%s: hand again: %v", machine, err)
			}
		}
	}
	pending, err := s.st.DueDeliveries() // one still held for an undo waits for the next sync
	if err != nil {
		return reply, err
	}
	// A laptop that acknowledges gets everything on its sync's last page,
	// after what's handed again: in the order it was queued (a "marked done"
	// handed again must not land after the "reopened" that took it back).
	handOut := !(acks && tr.More)
	if !handOut {
		pending = nil
	}
	for _, d := range pending {
		if d.Machine != machine {
			continue
		}
		sess, _, _ := s.st.GetSession(d.SessionID)
		// Another agent's message waits for no resume: the session is running
		// with docket's hooks, or it isn't delivered.
		if d.Kind == messageKind && (sess.State == "ended" || !sess.HasPlugin) {
			why := "that session has ended"
			if sess.State != "ended" {
				why = "that session doesn't have docket's plugin, so docket can't reach it"
			}
			s.messageUndeliverable(d, why)
			continue
		}
		if why := s.movedOn(sess); why != "" {
			s.dropDelivery(d, why)
			continue
		}
		if d.Kind == limitKind {
			// Records not yet ingested (this page's, an earlier page's) or
			// still to come (a backlog sent in pages) may say the session
			// carried on: hand it out at a sync that has none, or drop it
			// then.
			if tr.More || s.st.HasUnprocessed(d.SessionID) {
				continue
			}
			if why := staleNudge(sess, d); why != "" {
				s.st.DeliveryDropped(d.ID, why)
				continue
			}
		}
		// A live-only message (feedback, a notice) is for a running
		// session or nobody: it must not wait for, or cause, a resume.
		if (d.LiveOnly || d.Kind == limitKind) && (!sess.HasPlugin || sess.State == "ended") {
			s.st.DeliveryDropped(d.ID, "the session isn't running")
			continue
		}
		// Hand it over even if the session has ended: resuming it later runs
		// the SessionStart hook, which delivers what is waiting. (A question
		// to an ended laptop session waits there too; its sheet says so.) It's
		// claimed first, so two overlapping syncs can't both hand it out.
		if sess.HasPlugin && s.st.ClaimDeliveryAck(d.ID, d.Attempts, "mailbox", acks) {
			// It counts as sent from here. If this reply never reaches the
			// machine, a later sync hands it out again when the machine
			// acknowledges what it receives (an older docket doesn't: there,
			// nothing does; the deliverer leaves push machines to their syncs).
			reply.Deliveries = append(reply.Deliveries, mailbox.Delivery{ID: d.ID, ItemID: d.ItemID, SessionID: d.SessionID, Nonce: d.Nonce, Text: d.Text, Quiet: d.Quiet || neverWoken(sess)})
		}
	}
	if starts, err := s.st.Starts(machine, "pending"); err == nil && handOut {
		for _, st := range starts {
			if st.Op == "stop" && s.st.StartPending(machine, st.Name) {
				continue // it may still be starting that one: the stop goes with a later sync
			}
			// A new agent's run docket no longer means to stop (it was asked
			// something since): a stop handed out again after a lost reply
			// would end it.
			if st.Op == "stop" && store.IsHelper(st.IdeaID) {
				if r, ok := s.st.GetRun(st.Name); ok && r.State != store.RunStop {
					s.st.ExpireStart(st.ID)
					continue
				}
			}
			// The idea was dismissed, saved or started afresh meanwhile (a
			// start handed out again after a lost reply can be that old).
			if (st.Op == "trust" && !s.trustStillWanted(st)) || (st.Op == "start" && !s.startStillWanted(st)) {
				s.st.ExpireStart(st.ID)
				continue
			}
			if s.st.StartSentAck(st.ID, acks) { // handed out once, even if two syncs overlap
				reply.Starts = append(reply.Starts, StartCmd{ID: st.ID, Op: st.Op, Name: st.Name, Cwd: st.Cwd, Idea: st.IdeaID, Prompt: st.Prompt, Args: st.Args})
			}
		}
	}
	reply.WantBlobs, _ = s.st.MissingBlobs(machine)
	if have.Rules == "-" {
		// An older client: send rules when they changed, as before.
		if v := s.st.Get("rules:version"); v != "" && s.st.Get("rules:sent:"+machine) != v {
			md := s.RulesMarkdownFor(machine)
			reply.Rules = &md
			s.st.Set("rules:sent:"+machine, v)
		}
	} else if md := s.RulesMarkdownFor(machine); agentctx.Hash([]byte(md)) != have.Rules {
		reply.Rules = &md
	}
	if have.Context != "-" {
		if data, err := s.ContextFor(machine); err == nil && agentctx.Hash(data) != have.Context {
			c := string(data)
			reply.Context = &c
		}
	}
	s.st.Bump()
	return reply, nil
}

// ApplyRemotes records the git remotes a push machine reported for its
// mapped folders, so docket can clone them on the server.
func (s *Server) ApplyRemotes(machine string, raw []byte) {
	if len(raw) == 0 || string(raw) == "null" {
		return
	}
	var remotes map[string]string
	if json.Unmarshal(raw, &remotes) != nil {
		return
	}
	for dir, remote := range remotes {
		if cloneable(remote) && !filepath.IsAbs(remote) {
			s.st.SetDirRemote(machine, dir, remote)
		}
	}
}

// PutBlob stores an evidence file pushed by `docket sync`.
func (s *Server) PutBlob(sha string, r io.Reader) error { return s.saveBlob(sha, r) }

func firstNonEmptyStr(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

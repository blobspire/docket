package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/blobspire/docket/internal/store"
	"github.com/blobspire/docket/internal/ulid"
)

// Ideas: route each sent dictation, start a session for every idea that
// needs research (or building), and keep their state true. docket decides
// nothing for the human: the router and the sessions are agents, and an idea
// is only built after the human taps Build it (or said "just build it").

const (
	ideaStartTimeout = 10 * time.Minute // a start no session has answered
	laptopSilence    = 6 * time.Hour    // a laptop took a start and never said how it went
	routeAttempts    = 2
	stopAfterDone    = 2 * time.Hour  // an idea's session is stopped this long after the idea ended
	stopIdleProposal = 24 * time.Hour // a session idle this long on a proposal is stopped (an answer resumes it)
)

// Proposal options, as the item shows them.
const (
	ProposeBuild = "Build it"
	ProposeSave  = "Save for later"
)

func (s *Server) ideasTick(ctx context.Context) {
	s.finishStale()
	s.unstickRouting()
	s.watchIdeas(ctx)
	s.placeIdeas(ctx)
	s.routeDictations(ctx)
	s.placeIdeas(ctx) // what the router just made
	if last := s.st.Get("audio:pruned"); last != time.Now().Format("2006-01-02") {
		s.st.Set("audio:pruned", time.Now().Format("2006-01-02"))
		s.pruneAudio()
	}
}

// ---- routing ----------------------------------------------------------------

// unstickRouting puts back dictations a restart left half-routed.
func (s *Server) unstickRouting() {
	ds, _ := s.st.Dictations(store.DictRouting)
	for _, d := range ds {
		if time.Since(time.Unix(d.UpdatedAt, 0)) > 10*time.Minute {
			s.st.EditDictation(d.ID, func(x *store.Dictation) error {
				if x.Status == store.DictRouting {
					x.Status = store.DictSent
				}
				return nil
			})
		}
	}
}

func (s *Server) routeDictations(ctx context.Context) {
	ds, err := s.st.Dictations(store.DictSent)
	if err != nil {
		return
	}
	for _, d := range ds {
		if ctx.Err() != nil {
			return
		}
		s.routeOne(ctx, d)
	}
}

func (s *Server) routeOne(ctx context.Context, d store.Dictation) {
	d, err := s.st.EditDictation(d.ID, func(x *store.Dictation) error {
		if x.Status != store.DictSent {
			return errors.New("not waiting to be routed")
		}
		x.Status = store.DictRouting
		return nil
	})
	if err != nil {
		return
	}
	if d.AskItem != "" { // a question about an item: it goes to an agent as it is
		s.askDictation(d)
		return
	}
	out, err := s.route(ctx, d)
	if err == nil && len(out.Ideas) == 0 {
		err = errors.New("the router found no idea in it")
	}
	if err != nil {
		s.log.Printf("dictation %s: route: %v", d.ID, err)
		s.st.EditDictation(d.ID, func(x *store.Dictation) error {
			x.Attempts++
			x.Error = "routing failed: " + err.Error()
			x.Status = store.DictSent
			if x.Attempts >= routeAttempts {
				x.Status = store.DictFailed
			}
			return nil
		})
		return
	}
	for _, r := range out.Ideas {
		s.addRoutedIdea(d, r.Project, r.NewProject, r.Title, r.Body, r.Route, r.SessionID, r.Reason, r.Machine)
	}
	s.st.EditDictation(d.ID, func(x *store.Dictation) error {
		x.Status, x.Error = store.DictRouted, ""
		return nil
	})
}

// route asks the model where the dictation's ideas go. Tests replace the
// claude CLI with a script, as for the brain.
func (s *Server) route(ctx context.Context, d store.Dictation) (routed, error) {
	var out routed
	raw, _, err := s.runClaude(ctx, s.chiefDefaults().Claude, s.cfg.Ideas.RouterModel, s.routerPrompt(d), routeSchema, s.cfg.Ideas.BudgetUSD, 5*time.Minute)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("unreadable answer: %w", err)
	}
	return out, nil
}

// addRoutedIdea checks one routed idea and stores it. What the router got
// wrong falls back to something safe: an unknown project to the hint, an
// unknown session to research, an unknown machine to docket's own choice.
func (s *Server) addRoutedIdea(d store.Dictation, project, newDesc, title, body, route, sessionID, reason, machine string) {
	project = store.Slug(project)
	if !s.projectExists(project) {
		if project != "" && strings.TrimSpace(newDesc) != "" {
			s.st.EnsureProject(project, clipStr(strings.TrimSpace(newDesc), 200))
		} else if d.ProjectHint != "" && s.projectExists(d.ProjectHint) {
			project = d.ProjectHint
		} else {
			project = store.Unsorted
		}
	}
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		title = clipStr(strings.Join(strings.Fields(body), " "), 80)
	}
	i := store.Idea{ID: ulid.ShortID("idea"), DictationID: d.ID, Project: project, Title: clipStr(title, 120),
		Body: clipStr(strings.TrimSpace(firstNonEmptyStr(body, title)), 20000), Route: route, Reason: clipStr(strings.TrimSpace(reason), 400)}
	for _, m := range s.cfg.Machines {
		if strings.EqualFold(m.Name, strings.TrimSpace(machine)) {
			i.Want = m.Name
		}
	}
	if i.Want != "" && !s.mayWork(i.Want, i.Project) {
		i.Want = "" // a shared machine takes only its own projects' ideas
	}
	var sess store.Session
	if route == "send" {
		x, ok, _ := s.st.GetSession(sessionID)
		if ok && x.HasPlugin && x.State != "ended" && s.mayWork(x.Machine, i.Project) {
			sess = x
		} else {
			i.Route = "research"
			i.Reason = strings.TrimSpace(i.Reason + " (the session to send it to isn't running, so it's researched instead)")
		}
	}
	switch i.Route {
	case "save":
		i.Status = store.IdeaSaved
	case "send":
		i.Status, i.SessionID, i.Machine = store.IdeaSent, sess.ID, sess.Machine
		i.Want = "" // it's where that session is; researching it later can be anywhere
	case "build":
		i.Status = store.IdeaQueued
	default:
		i.Route, i.Status = "research", store.IdeaQueued
	}
	if err := s.st.AddIdea(i); err != nil {
		s.log.Printf("idea: %v", err)
		return
	}
	if i.Status == store.IdeaSent {
		nonce := randomNonce()
		text := fmt.Sprintf("[docket #%s] %s dictated this for you in docket (%s):\n\n%s", nonce, s.cfg.Person, i.ID, i.Body)
		if d.Source == "voice" {
			text += "\n\n(It came from speech-to-text, so a word may be wrong.)"
		}
		s.st.AddDelivery(store.Delivery{ID: ulid.New(time.Now()), Machine: sess.Machine, SessionID: sess.ID, Nonce: nonce, Text: text})
		s.kickDeliver()
	}
}

func (s *Server) projectExists(name string) bool {
	if name == "" {
		return false
	}
	ps, _ := s.st.Projects(false)
	for _, p := range ps {
		if p.Name == name {
			return true
		}
	}
	return false
}

// ---- placement and starts ---------------------------------------------------

// placeIdeas starts sessions for queued ideas while there are free slots.
func (s *Server) placeIdeas(ctx context.Context) {
	all, err := s.st.Ideas(store.IdeaQueued, store.IdeaWaiting, store.IdeaStarting, store.IdeaResearching, store.IdeaBuilding)
	if err != nil {
		return
	}
	running := 0
	for _, i := range all {
		if store.IdeaRunning(i.Status) {
			running++
		}
	}
	for _, i := range all {
		if i.Status != store.IdeaQueued && i.Status != store.IdeaWaiting {
			continue
		}
		if running >= s.cfg.Ideas.MaxRunning || ctx.Err() != nil {
			return
		}
		if s.placeOne(ctx, i) {
			running++
		}
	}
}

// placeOne finds where an idea runs and starts its session there. It
// reports whether a start went out.
func (s *Server) placeOne(ctx context.Context, i store.Idea) bool {
	// An earlier idea in this pass may have taken minutes to clone.
	i, ok, err := s.st.GetIdea(i.ID)
	if err != nil || !ok || (i.Status != store.IdeaQueued && i.Status != store.IdeaWaiting) {
		return false
	}
	sp, wait, err := s.place(ctx, i)
	if ctx.Err() != nil {
		return false // docket is shutting down: it stays queued
	}
	moved := errors.New("Run anywhere was chosen meanwhile") // the next pass places it
	if err != nil || wait {
		s.st.EditIdea(i.ID, func(x *store.Idea) error {
			if x.Status != store.IdeaQueued && x.Status != store.IdeaWaiting {
				return nil
			}
			if x.Want != i.Want {
				return moved
			}
			if wait {
				x.Status = store.IdeaWaiting // keeps the last error, if any
				return nil
			}
			x.Status, x.Error = store.IdeaFailed, err.Error()
			return nil
		})
		return false
	}
	// Claim it before starting anything: a dismiss or save that landed
	// meanwhile wins, and once it's starting the page won't take one.
	old := i
	run := ""
	claimed, err := s.st.ClaimIdea(i.ID, func(x *store.Idea) error {
		if x.Status != store.IdeaQueued && x.Status != store.IdeaWaiting {
			return errors.New("no longer queued")
		}
		if x.Want != i.Want {
			return moved
		}
		x.Attempts++
		run = fmt.Sprintf("%s-%d", x.ID, x.Attempts) // never the name of an earlier try's session
		x.Status, x.Error = store.IdeaStarting, ""
		x.Machine, x.Dir, x.Place, x.SessionName, x.StartedAt = sp.m.Name, sp.dir, sp.describe(), run, time.Now().Unix()
		x.SessionID, x.StoppedAt = "", 0
		return nil
	})
	if err != nil {
		return false
	}
	if old.SessionName != "" && old.SessionName != run {
		s.stopRun(ctx, old.Machine, old.SessionName, old.ID) // an earlier try's session, if it's still there
	}
	d, _, _ := s.st.GetDictation(claimed.DictationID)
	prompt := s.researchPrompt(claimed, d, sp)
	args := s.ideaClaudeArgs()
	if sp.m.Mode == "push" {
		err = s.st.AddStart(store.Start{ID: ulid.Fresh(time.Now()), Machine: sp.m.Name, Op: "start", Name: run, Cwd: sp.dir, IdeaID: i.ID, Prompt: prompt, Args: args})
	} else {
		err = s.startSession(ctx, sp.m, prompt, append([]string{"session", "start", "--name", run, "--cwd", sp.dir, "--idea", i.ID, "--"}, args...))
	}
	if err != nil {
		s.st.EditIdea(i.ID, func(x *store.Idea) error {
			if x.Status == store.IdeaStarting && x.SessionName == run {
				x.Status, x.Error = store.IdeaFailed, "couldn't start a session on "+sp.m.Name+": "+err.Error()
			}
			return nil
		})
		return false
	}
	return true
}

func (s *Server) ideaClaudeArgs() []string {
	args := append([]string{}, s.cfg.Ideas.ClaudeArgs...)
	for _, a := range args {
		if a == "--model" || strings.HasPrefix(a, "--model=") {
			return args
		}
	}
	return append(args, "--model", s.cfg.Ideas.Model)
}

func (s *Server) startSession(ctx context.Context, m Machine, prompt string, args []string) error {
	if s.startFn != nil {
		return s.startFn(ctx, m, prompt, args)
	}
	_, err := s.remote(ctx, m, strings.NewReader(prompt), args...)
	return err
}

// localMachine is the server's own machine, where clones and scratch folders go.
func (s *Server) localMachine() (Machine, bool) {
	for _, m := range s.cfg.Machines {
		if m.Mode == "local" {
			return m, true
		}
	}
	return Machine{}, false
}

// place picks where an idea's session runs, first match wins. A laptop
// comes last: its agents stop when it's closed or offline.
//  1. the project's lead, on a machine docket can always reach
//  2. another folder of the project on such a machine
//  3. a clone of its repository on the server
//  4. its lead or folder on a laptop, waiting for it if it's asleep (there's
//     nothing the server can clone)
//  5. no folder anywhere (a new project): a scratch folder on the server
//
// An idea that has to run on one machine (i.Want) only looks there, and
// fails if it can't run there.
func (s *Server) place(ctx context.Context, i store.Idea) (sp spot, wait bool, err error) {
	return s.placeProject(ctx, i.Project, s.failedStarts(i.ID, i.ResetAt), s.tiedTo(i), "")
}

// failedStarts is the laptops a start for an idea (or a helper) failed on
// since the last fresh try, and why.
func (s *Server) failedStarts(id string, since int64) map[string]string {
	avoid := map[string]string{}
	starts, _ := s.st.StartsForIdea(id)
	for _, st := range starts {
		if st.Op == "start" && st.Status == "failed" && st.CreatedAt > since {
			if _, seen := avoid[st.Machine]; !seen {
				avoid[st.Machine] = firstNonEmptyStr(st.Error, "it failed")
			}
		}
	}
	return avoid
}

// placeProject is place for any session of a project. It skips the machines
// in avoid, which says why each can't take it, and only looks on want, if
// it's given. A folder of the project on prefer comes first, if that machine
// is always on. When it says to wait, sp.away is the laptop to wait for, if
// there is one. A shared machine takes only its own projects' work.
func (s *Server) placeProject(ctx context.Context, project string, avoid map[string]string, want, prefer string) (sp spot, wait bool, err error) {
	if want != "" && !s.mayWork(want, project) {
		want = "" // never another project's work on a shared machine
	}
	all, _ := s.st.ProjectHomes(project)
	var homes []store.Home
	for _, h := range all {
		if s.mayWork(h.Machine, project) {
			homes = append(homes, h)
		}
	}
	var known []spot // the project's folders, its leads' first
	for _, l := range s.cfg.Leads {
		if m, ok := s.cfg.Machine(l.Machine); ok && l.Project == project && l.On() {
			known = append(known, spot{m: m, dir: l.Dir, kind: "home"})
		}
	}
	for _, h := range homes {
		if m, ok := s.cfg.Machine(h.Machine); ok && !h.Clone {
			known = append(known, spot{m: m, dir: h.Dir, kind: "home"})
		}
	}
	allowed := func(m Machine) bool { return want == "" || m.Name == want }

	for _, only := range []string{prefer, ""} {
		for _, k := range known {
			if _, bad := avoid[k.m.Name]; k.m.Mode != "push" && allowed(k.m) && !bad && (only == "" || k.m.Name == only) {
				return k, false, nil
			}
		}
	}

	local, hasLocal := s.localMachine()
	if _, bad := avoid[local.Name]; bad || !allowed(local) {
		hasLocal = false
	}
	remote := ""
	for _, h := range homes {
		if s.ownRemote(h) && cloneableHere(h.Remote) {
			remote = h.Remote
			break
		}
	}
	if remote != "" && hasLocal {
		dir, err := s.ensureClone(ctx, local, project, remote)
		if err != nil {
			return sp, false, err
		}
		sp = spot{m: local, dir: dir, kind: "clone", remote: remote}
		for _, k := range known {
			if k.m.Mode == "push" {
				sp.away = k.m.Name + ":" + k.dir
				break
			}
		}
		return sp, false, nil
	}

	awake := s.awakeMachines()
	away, failed := "", ""
	for _, k := range known {
		if k.m.Mode != "push" || !allowed(k.m) {
			continue
		}
		if why, bad := avoid[k.m.Name]; bad {
			failed = firstNonEmptyStr(failed, fmt.Sprintf("couldn't start on %s (%s)", k.m.Name, why))
			continue
		}
		if awake[k.m.Name] {
			return k, false, nil
		}
		away = firstNonEmptyStr(away, k.m.Name+":"+k.dir)
	}
	switch {
	case away != "":
		return spot{away: away}, true, nil
	case failed != "" && want != "":
		return sp, false, fmt.Errorf("%s, where this has to run; fix that, then Try again, or choose Run anywhere", failed)
	case failed != "":
		// Waiting only helps if the machine with its code can take it.
		return sp, false, fmt.Errorf("%s, and there's no repository to clone; fix that, then Try again", failed)
	case want != "" && (!hasLocal || len(homes) > 0 || len(known) > 0):
		why := fmt.Sprintf("this has to run on %s, but docket doesn't know a folder for %s there. Choose Run anywhere to let docket pick a machine", want, firstNonEmptyStr(project, store.Unsorted))
		if project != "" && project != store.Unsorted {
			why += fmt.Sprintf(", or have an agent in its repository on %s file something with --project %s, then Try again", want, project)
		}
		return sp, false, errors.New(why)
	case len(homes) > 0:
		return sp, true, nil
	}
	if !hasLocal {
		return sp, false, errors.New("no folder for this project, and no local machine to make one on")
	}
	sp, err = s.scratch(local, project)
	return sp, false, err
}

// scratch is a folder on the server for work with no code of its own.
func (s *Server) scratch(local Machine, name string) (spot, error) {
	dir := filepath.Join(s.cfg.DataDir, "workspaces", firstNonEmptyStr(store.Slug(name), store.Unsorted))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return spot{}, err
	}
	return spot{m: local, dir: dir, kind: "workspace"}, nil
}

// ownRemote reports a repository docket may clone for a folder: one one of
// your own machines reported. A shared machine's (other people use it) is
// never cloned: the server would run code someone else chose.
func (s *Server) ownRemote(h store.Home) bool {
	m, ok := s.cfg.Machine(h.Machine)
	return ok && !m.Shared
}

// cloneMark is set in the git config of every clone docket makes. Nothing
// else says who made a checkout: a person's can be at the same path, with
// the same origin.
const cloneMark = "docket.clone"

// cloneLimit is how long git gets to clone or update a repository.
const cloneLimit = 5 * time.Minute

// ensureClone clones a project's repository into [ideas] clone_dir on the
// server (or updates the clone made last time) and maps it to the project.
// It only uses clones docket made: anyone else's checkout may be on another
// branch or hold unfinished work, so the clone goes beside it.
func (s *Server) ensureClone(ctx context.Context, m Machine, project, remote string) (string, error) {
	if !cloneable(remote) {
		return "", fmt.Errorf("docket only clones https, ssh or git@ remotes, not %q", remote)
	}
	name := strings.TrimSuffix(filepath.Base(strings.TrimRight(remote, "/")), ".git")
	if name == "" || name == "." || name == "/" || strings.HasPrefix(name, "-") {
		return "", fmt.Errorf("can't tell a folder name from %s", remote)
	}
	select { // one at a time: ideas and helpers can need the same one at once
	case s.cloning <- struct{}{}:
		defer func() { <-s.cloning }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	root := expand(s.cfg.Ideas.CloneDir)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(root) // sessions report real paths
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, cloneLimit)
	defer cancel()

	names := []string{name, name + "-docket"}
	for n := 2; n < 10; n++ {
		names = append(names, fmt.Sprintf("%s-docket-%d", name, n))
	}
	free := ""
	for _, n := range names {
		d := filepath.Join(root, n)
		if _, err := os.Lstat(d); errors.Is(err, os.ErrNotExist) {
			free = firstNonEmptyStr(free, d)
			continue
		} else if err != nil {
			return "", err
		}
		if isDocketsClone(ctx, d, remote) {
			if err := updateClone(ctx, d); err != nil {
				s.log.Printf("couldn't update %s: %v", d, err)
			}
			return d, s.st.AddClone(m.Name, d, project, remote, false)
		}
	}
	if free == "" {
		return "", fmt.Errorf("every name docket would use for a clone of %s in %s is taken (%s to %s)", remote, root, names[0], names[len(names)-1])
	}

	// Clone into a folder only docket uses, then move it into place. Only
	// that folder is ever deleted, and a directory can't be renamed over a
	// file or a folder with anything in it.
	tmp, err := os.MkdirTemp(root, ".docket-clone-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	made := filepath.Join(tmp, name)
	// ErrWaitDelay: the clone worked, but something git started is still
	// holding its output open.
	out, err := gitCmd(ctx, "clone", "-q", "-o", "origin", "-c", cloneMark+"=true", "--", remote, made).CombinedOutput()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("git clone %s: timed out", remote)
		}
		return "", fmt.Errorf("git clone %s: %s", remote, clipErr(firstNonEmptyStr(string(out), err.Error())))
	}
	if err := os.Rename(made, free); err != nil {
		return "", fmt.Errorf("couldn't move the new clone into place, so Try again: %w", err)
	}
	return free, s.st.AddClone(m.Name, free, project, remote, true)
}

// updateClone brings docket's clone up to date. It's best effort: a dirty
// tree or a diverged branch keeps what it has. Only the download can be
// stopped. Killing git while it writes files would leave some of them
// changed, and a lock that stops every later update.
func updateClone(ctx context.Context, dir string) error {
	if err := gitCmd(ctx, "-C", dir, "fetch", "-q").Run(); err != nil {
		return fmt.Errorf("git fetch: %w", err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := gitCmd(context.WithoutCancel(ctx), "-C", dir, "merge", "--ff-only", "-q", "@{upstream}").Run(); err != nil {
		return fmt.Errorf("git merge: %w", err)
	}
	return nil
}

// isDocketsClone reports whether docket made the checkout in dir, from
// remote. It reads that folder's own config, never a repository around it.
func isDocketsClone(ctx context.Context, dir, remote string) bool {
	get := func(key string) string {
		out, _ := gitCmd(ctx, "config", "--file", filepath.Join(dir, ".git", "config"), "--get", key).Output()
		return strings.TrimSpace(string(out))
	}
	return get(cloneMark) == "true" && sameRemote(get("remote.origin.url"), remote)
}

// gitCmd runs git without prompting. When ctx ends, so does everything git
// started (ssh, say), which would otherwise hold its output open and could
// go on writing.
func gitCmd(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// cloneableHere is whether the server can try to clone a remote: a folder
// has to be on the server, not on the laptop that reported it.
func cloneableHere(remote string) bool {
	if filepath.IsAbs(remote) {
		if _, err := os.Stat(remote); err != nil {
			return false
		}
	}
	return cloneable(remote)
}

// cloneable accepts the remotes docket will clone: https, ssh, scp-like
// git@host:path, or a folder on the server itself.
func cloneable(remote string) bool {
	switch {
	case strings.ContainsAny(remote, " \t\r\n") || strings.HasPrefix(remote, "-"):
		return false
	case strings.HasPrefix(remote, "https://"), strings.HasPrefix(remote, "ssh://"):
		return true
	case strings.HasPrefix(remote, "git@") && strings.Contains(remote, ":") && !strings.Contains(remote, "::"):
		return true
	case filepath.IsAbs(remote) && !strings.Contains(remote, "::"):
		return true
	}
	return false
}

// sameRemote compares two git URLs, ignoring the forms that name the same
// repository (https vs ssh, a trailing .git).
func sameRemote(a, b string) bool {
	norm := func(u string) string {
		u = strings.ToLower(strings.TrimSpace(u))
		u = strings.TrimSuffix(strings.TrimRight(u, "/"), ".git")
		for _, p := range []string{"https://", "http://", "ssh://", "git://"} {
			u = strings.TrimPrefix(u, p)
		}
		u = strings.TrimPrefix(u, "git@")
		if at := strings.LastIndex(u, "@"); at >= 0 {
			u = u[at+1:]
		}
		return strings.Replace(u, ":", "/", 1)
	}
	return norm(a) == norm(b)
}

// ---- keeping ideas true -------------------------------------------------------

func (s *Server) watchIdeas(ctx context.Context) {
	ideas, err := s.st.Ideas(store.IdeaStarting, store.IdeaResearching, store.IdeaBuilding, store.IdeaProposed,
		store.IdeaBuilt, store.IdeaSaved, store.IdeaDismissed, store.IdeaFailed)
	if err != nil {
		return
	}
	now := time.Now()
	for _, i := range ideas {
		var sess store.Session
		has := false
		if i.SessionID != "" {
			sess, has, _ = s.st.GetSession(i.SessionID)
		}
		switch i.Status {
		case store.IdeaStarting:
			s.watchStart(ctx, i, now)
		case store.IdeaFailed:
			s.recheckFailedStart(ctx, i)
		case store.IdeaResearching, store.IdeaBuilding:
			if has && sess.State == "ended" && sess.EndedAt > 0 && now.Sub(time.Unix(sess.EndedAt, 0)) > 2*time.Minute {
				what := "before it proposed anything"
				if i.Status == store.IdeaBuilding {
					what = "before it finished building"
				}
				s.st.EditIdea(i.ID, func(x *store.Idea) error {
					if x.Status == i.Status {
						x.Status, x.Error = store.IdeaFailed, "the session ended "+what
					}
					return nil
				})
			}
		case store.IdeaProposed:
			if has && sess.State == "idle" && now.Sub(time.Unix(sess.LastEventAt, 0)) > stopIdleProposal {
				if m, ok := s.cfg.Machine(sess.Machine); ok && m.Mode != "push" {
					s.stopIdeaSession(ctx, i, sess)
				}
			}
		default: // ended: stop its session after a while
			// Only an idle one: a session busy, or waiting on a permission
			// prompt (resumed for a question, say), is still at work.
			if i.SessionName != "" && i.Route != "send" && i.EndedAt > 0 && now.Sub(time.Unix(i.EndedAt, 0)) > stopAfterDone &&
				(!has || sess.State == "idle" || sess.State == "") {
				s.stopIdeaSession(ctx, i, sess)
			}
		}
	}
}

// watchStart notices a start that never became a session.
func (s *Server) watchStart(ctx context.Context, i store.Idea, now time.Time) {
	if i.SessionID != "" {
		return
	}
	age := now.Sub(time.Unix(i.StartedAt, 0))
	m, _ := s.cfg.Machine(i.Machine)
	if m.Mode != "push" && age >= trustCheckAfter && s.checkTrust(ctx, m, i) {
		return // waits for the human to trust its folder (a push machine says so when it syncs)
	}
	if m.Mode == "push" && s.trustPending(i) {
		// The human's Trust the folder waits for the laptop to wake: held a
		// while, then failed with the button kept, so the late answer's
		// session can still revive it.
		if age > laptopSilence {
			s.st.EditIdea(i.ID, func(x *store.Idea) error {
				if x.Status == store.IdeaStarting && x.SessionID == "" && x.SessionName == i.SessionName {
					x.Status, x.Blocked = store.IdeaFailed, blockedTrust
					x.Error = i.Machine + " hasn't synced since you tapped Trust the folder; it answers when it wakes, and the session goes on"
				}
				return nil
			})
		}
		return
	}
	if age < ideaStartTimeout {
		return
	}
	if m.Mode == "push" {
		starts, _ := s.st.StartsForIdea(i.ID)
		found := false
		fail := func(why string) {
			s.st.EditIdea(i.ID, func(x *store.Idea) error {
				if x.Status == store.IdeaStarting && x.SessionID == "" && x.SessionName == i.SessionName {
					x.Status, x.Error = store.IdeaFailed, why
				}
				return nil
			})
		}
		for _, st := range starts {
			if st.Op != "start" || st.Name != i.SessionName {
				continue
			}
			found = true
			switch {
			case st.Status == "pending" && s.st.ExpireStart(st.ID):
				// Never handed out (the laptop went to sleep): place it again.
				s.st.EditIdea(i.ID, func(x *store.Idea) error {
					if x.Status == store.IdeaStarting && x.SessionID == "" && x.SessionName == i.SessionName {
						x.Status, x.Error = store.IdeaQueued, i.Machine+" went to sleep before it picked this up"
					}
					return nil
				})
			case st.Status == "sent" && now.Sub(time.Unix(st.SentAt, 0)) > laptopSilence:
				// Handed out: it may yet run there, so never start a second one.
				fail(i.Machine + " took the session but never reported it started; check tmux there (" + i.SessionName + "), then Try again")
			case st.Status == "started" && now.Sub(time.Unix(i.StartedAt, 0)) > 3*ideaStartTimeout:
				fail("the session started on " + i.Machine + " but never reported in (Claude may have failed to launch); check `tmux attach -t " + i.SessionName + "` there, then Try again")
			case st.Status == "failed":
				fail("couldn't start on " + i.Machine + ": " + st.Error)
			case st.Status == "expired" && st.Error == store.NeverAcked:
				fail(i.Machine + " never confirmed it got the session's start (its syncs' replies kept getting lost); Try again")
			}
		}
		if !found {
			// Claimed, but its start never got queued (a crash between the
			// two): nothing went out, so place it again.
			s.st.EditIdea(i.ID, func(x *store.Idea) error {
				if x.Status == store.IdeaStarting && x.SessionID == "" && x.SessionName == i.SessionName {
					x.Status = store.IdeaQueued
				}
				return nil
			})
		} else if now.Sub(time.Unix(i.StartedAt, 0)) > laptopSilence {
			fail("no session reported in on " + i.Machine + " for " + i.SessionName + "; check tmux there, then Try again")
		}
		return
	}
	s.st.EditIdea(i.ID, func(x *store.Idea) error {
		if x.Status == store.IdeaStarting && x.SessionID == "" {
			x.Status = store.IdeaFailed
			x.Error = fmt.Sprintf("the session on %s didn't report in within %d minutes (check `tmux attach -t %s` there)", i.Machine, int(ideaStartTimeout.Minutes()), i.SessionName)
		}
		return nil
	})
}

// stopIdeaSession ends the tmux session docket started for an idea. A later
// answer resumes it.
func (s *Server) stopIdeaSession(ctx context.Context, i store.Idea, sess store.Session) {
	if i.SessionName == "" || (i.StoppedAt > 0 && time.Since(time.Unix(i.StoppedAt, 0)) < 10*time.Minute) {
		return
	}
	s.stopRun(ctx, firstNonEmptyStr(sess.Machine, i.Machine), i.SessionName, i.ID)
	s.st.EditIdea(i.ID, func(x *store.Idea) error { x.StoppedAt = time.Now().Unix(); return nil })
}

// stopRun ends one tmux session docket started for an idea, on its machine.
func (s *Server) stopRun(ctx context.Context, machine, name, ideaID string) {
	m, ok := s.cfg.Machine(machine)
	if !ok || name == "" {
		return
	}
	var err error
	if m.Mode == "push" {
		err = s.st.AddStart(store.Start{ID: ulid.Fresh(time.Now()), Machine: m.Name, Op: "stop", Name: name, IdeaID: ideaID})
	} else if s.startFn == nil { // tests replace starts; they never stop real sessions
		_, err = s.remote(ctx, m, nil, "session", "stop", "--name", name)
	}
	if err != nil {
		s.log.Printf("idea %s: stop %s: %v", ideaID, name, err)
	}
}

// ---- the human's decisions ------------------------------------------------------

// ideaDecided keeps an idea in step with what the human did to its proposal.
func (s *Server) ideaDecided(before store.Item, a Action, undoing int64) error {
	i, ok := s.st.IdeaByItem(before.ID)
	if !ok {
		return nil
	}
	after, _, _ := s.st.GetItem(before.ID)
	switch a.Kind {
	case "stash", "done", "dismiss", "noise":
		// What a stash or a close of an email proposal put away, and what it
		// left the idea as, for its own Undo.
		if emailProposal(before, i) {
			was, sess := s.putAwayWas(i), ""
			if i.Status == store.IdeaBuilt && approvedBuild(before) && before.AnsweredAt > i.EndedAt {
				// Build it chosen again on built work, not started yet: it's
				// taken back with the rest.
				was = "again:" + strconv.FormatInt(i.EndedAt, 10)
				s.st.EditIdea(i.ID, func(x *store.Idea) error {
					if x.Status != store.IdeaBuilt || x.EndedAt != i.EndedAt {
						return errUnchanged
					}
					x.EndedAt = max(time.Now().Unix(), before.AnsweredAt)
					return nil
				})
			}
			if was == store.IdeaFailed && i.SessionID != "" && !s.st.IsOwnEmailBuild(i) {
				sess = i.SessionID + " " + i.SessionName // an agent of yours had it
			}
			defer func() {
				if did, action, _, _ := s.st.TopDecision(before.ID); did != 0 && action == a.Kind {
					now, _, _ := s.st.GetIdea(i.ID)
					s.st.Set(putAwayKey+strconv.FormatInt(did, 10), was+"\n"+s.ideaState(now)+"\n"+sess)
				}
			}()
		}
	case "undo":
		if done, err := s.undoPutAway(before, after, i, undoing, a.reopening); done || err != nil {
			return err
		}
		// Nothing of its own to bring back: as for any other undo.
	}
	next := ""
	switch a.Kind {
	case "choose":
		if a.Option >= 0 && a.Option < len(before.Options) {
			switch before.Options[a.Option] {
			case ProposeBuild:
				next = store.IdeaBuilding
			case ProposeSave:
				next = store.IdeaSaved
			}
		}
	case "approve":
		next = store.IdeaBuilding
	case "done", "dismiss", "noise":
		if closedStatus(after.Status) {
			next = store.IdeaDismissed
		}
	case "stash":
		next = store.IdeaSaved
	case "undo", "reopen":
		// Back to what the item says now: open, or the answer it had before
		// it was saved for later or closed. (Undoing anything else, a move
		// say, changes nothing here.)
		if after.Status == "open" {
			next = store.IdeaProposed
		}
	}
	if next == "" || next == i.Status {
		return nil
	}
	// What shipped stays that way. But an agent can say so and go on working,
	// so taking back the go-ahead for work from an email still stops it.
	if i.Status == store.IdeaBuilt && !(emailProposal(before, i) && next == store.IdeaProposed) {
		return nil
	}
	if emailProposal(before, i) {
		return s.emailIdeaDecided(i, next)
	}
	_, err := s.st.EditIdea(i.ID, func(x *store.Idea) error {
		x.Status = next
		if next == store.IdeaBuilding {
			x.Error = ""
		}
		return nil
	})
	return err
}

// putAwayKey holds, for each decision that stashed or closed an email
// proposal (by its id), what it put away (see putAwayWas), the idea's state
// it left (ideaState), and the session of an agent of yours whose work had
// failed ("id run"), on three lines.
const putAwayKey = "idea:put-away:"

// ideaState is what an Undo checks hasn't changed since a put-away: if it
// has (an agent took the idea up, the Ideas page acted on it, it was built),
// what was put away isn't brought back.
func (s *Server) ideaState(i store.Idea) string { return ideaStateWith(i, s.st.IdeaTouches(i.ID)) }

// ideaStateWith is ideaState given its touches (read outside a transaction).
func ideaStateWith(i store.Idea, touches string) string {
	return i.Status + "|" + i.SessionID + "|" + i.SessionName + "|" + touches
}

// putAwayWas is what an Undo of that stash or close brings back: "build"
// when docket's own build of your approval was under way or about to start
// (not an agent's that took the idea up),
// what it was when it had failed or been saved or dismissed, and "" for
// anything else (nothing to bring back, or an agent of yours had taken it
// up, which carries on anyway).
func (s *Server) putAwayWas(i store.Idea) string {
	switch {
	case i.Status == store.IdeaFailed, i.Status == store.IdeaSaved, i.Status == store.IdeaDismissed:
		return i.Status
	case i.Status == store.IdeaProposed && i.SessionID == "", i.Status == store.IdeaQueued, i.Status == store.IdeaWaiting:
		return "build" // about to start
	case (i.Status == store.IdeaStarting || i.Status == store.IdeaBuilding) && s.st.IsOwnEmailBuild(i):
		return "build" // docket's own, under way
	}
	return ""
}

// undoPutAway follows an Undo of a decision that stashed or closed an email
// proposal: what that put away comes back, if the idea is still as it left
// it. A build comes back as a new build (the one called off stays stopped).
// It reports whether it dealt with the idea: false leaves it to follow the
// item, as for any undo.
func (s *Server) undoPutAway(before, after store.Item, i store.Idea, undoing int64, reopening bool) (bool, error) {
	if undoing == 0 || !emailProposal(before, i) {
		return false, nil
	}
	if did, _, _, _ := s.st.TopDecision(before.ID); did == undoing {
		return false, nil // it wasn't undone after all
	}
	key := putAwayKey + strconv.FormatInt(undoing, 10)
	rec := s.st.Get(key)
	if rec == "" {
		return false, nil
	}
	s.st.Set(key, "")
	was, left, _ := strings.Cut(rec, "\n")
	left, sess, _ := strings.Cut(left, "\n")
	if s.ideaState(i) != left {
		return true, nil // an agent has it, or it was acted on since: it stays as it is
	}
	again := strings.HasPrefix(was, "again:")
	// (A build comes back only to your go-ahead standing again: not if the
	// agent closed the proposal too, and your close's undo leaves theirs.)
	if reopening || was == "" || (was == "build" || again) && (!approvedBuild(after) || after.Status != "answered") {
		return false, nil // nothing to bring back (Reopen takes back your approval): back to what the item says
	}
	touches := s.st.IdeaTouches(i.ID)
	_, err := s.st.EditIdea(i.ID, func(x *store.Idea) error {
		if ideaStateWith(*x, touches) != left || x.Status == was {
			return errUnchanged
		}
		if again { // the build of it again you'd asked for
			x.EndedAt, _ = strconv.ParseInt(strings.TrimPrefix(was, "again:"), 10, 64)
			return nil
		}
		if was != "build" {
			x.Status = was
			if sess != "" && x.SessionID == "" { // an agent's: Try again tells it to carry on, as before
				x.SessionID, x.SessionName, _ = strings.Cut(sess, " ")
			}
			return nil
		}
		x.Status, x.SessionID, x.Error = store.IdeaProposed, "", ""
		return nil
	})
	if errors.Is(err, errUnchanged) {
		return true, nil
	}
	s.kickIdeas()
	return true, err
}

// emailIdeaDecided follows a decision on a proposal docket filed from an
// email. No session wrote it, so nothing is delivered: Build it is started
// by startEmailBuilds once the Undo window has passed, and anything else
// takes that go-ahead back. What shipped stays that way.
func (s *Server) emailIdeaDecided(i store.Idea, next string) error {
	if next == store.IdeaBuilding {
		return nil // startEmailBuilds starts it after the Undo window
	}
	return s.callOff(i, func(x *store.Idea) error {
		if x.Status != store.IdeaBuilt {
			x.Status, x.SessionID = next, ""
		}
		return nil
	})
}

// callOff takes back the human's go-ahead for i's proposal, which docket
// filed from an email, and changes the idea. From here on nothing reaches a
// build docket started on it, so nothing resumes it (movedOn). It's stopped
// now, and again until its machine says it's gone (stopRuns): it may be out
// of reach, or only just starting.
func (s *Server) callOff(i store.Idea, edit func(*store.Idea) error) error {
	off, err := s.st.CallOff(i.ID, i.ItemID, "that work was called off", edit)
	if err != nil || len(off) == 0 {
		return err
	}
	s.stopRun(context.Background(), off[0].Machine, off[0].Name, i.ID)
	s.kickHelpers()
	return nil
}

// ---- the Ideas page's buttons ---------------------------------------------------

func (s *Server) ideaAct(w http.ResponseWriter, r *http.Request) {
	id, action := r.PathValue("id"), r.PathValue("action")
	i, ok, err := s.st.GetIdea(id)
	if err == nil && !ok {
		err = errors.New("no such idea")
	}
	if err == nil {
		err = s.doIdeaAct(r.Context(), i, action)
	}
	s.actDone(w, r, "/ideas", err)
}

func (s *Server) doIdeaAct(ctx context.Context, i store.Idea, action string) (err error) {
	defer func() {
		if err == nil { // acted on here: an Undo of an earlier put-away leaves it as it is
			s.st.TouchIdea(i.ID)
		}
	}()
	switch action {
	case "research", "build":
		_, err := s.st.EditIdea(i.ID, func(x *store.Idea) error {
			if store.IdeaRunning(x.Status) || x.Status == store.IdeaProposed {
				return errors.New("an agent is already on it")
			}
			x.Route, x.Status, x.Error = action, store.IdeaQueued, ""
			x.SessionID, x.ItemID, x.ResetAt = "", "", time.Now().Unix()
			return nil
		})
		s.kickIdeas()
		return err
	case "save":
		return s.putAway(i, func(x *store.Idea) error {
			if store.IdeaRunning(x.Status) {
				return errors.New("an agent is working on it")
			}
			x.Status, x.Error = store.IdeaSaved, ""
			return nil
		})
	case "dismiss":
		if err := s.putAway(i, func(x *store.Idea) error {
			if store.IdeaRunning(x.Status) {
				return errors.New("an agent is working on it; dismiss its proposal when it comes")
			}
			x.Status = store.IdeaDismissed
			return nil
		}); err != nil {
			return err
		}
		if i.ItemID != "" {
			if it, ok, _ := s.st.GetItem(i.ItemID); ok && !closedStatus(it.Status) {
				return s.st.SetStatus(it.ID, "dismissed", "dismissed from the Ideas page", "dismiss")
			}
		}
		return nil
	case "anywhere": // it was tied to one machine: let docket pick
		_, err := s.st.EditIdea(i.ID, func(x *store.Idea) error {
			if !s.canRunAnywhere(*x) {
				return errors.New("it isn't waiting for one machine")
			}
			x.Want, x.Status, x.Error, x.ResetAt = "", store.IdeaQueued, "", time.Now().Unix()
			return nil
		})
		s.kickIdeas()
		return err
	case "trust":
		return s.trustIdea(ctx, i)
	case "retry":
		if i.Status != store.IdeaFailed {
			return errors.New("only a failed idea can be retried")
		}
		// A session that exists picks up where it left off (an ended one is
		// resumed); otherwise start afresh.
		if sess, ok, _ := s.st.GetSession(i.SessionID); ok && i.SessionID != "" {
			nonce := randomNonce()
			what := "research it and file your proposal with docket propose"
			if i.Route == "build" || i.ItemID != "" {
				what = "finish the work, then run docket idea done " + i.ID
			}
			if err := s.st.AddDelivery(store.Delivery{ID: ulid.New(time.Now()), Machine: sess.Machine, SessionID: sess.ID, Nonce: nonce,
				Text: fmt.Sprintf("[docket #%s] Please carry on with %s (%q): %s.", nonce, i.ID, i.Title, what)}); err != nil {
				return err
			}
			s.kickDeliver()
			next := store.IdeaResearching
			if i.ItemID != "" || i.Route == "build" {
				next = store.IdeaBuilding
			}
			_, err := s.st.EditIdea(i.ID, func(x *store.Idea) error { x.Status, x.Error = next, ""; return nil })
			return err
		}
		_, err := s.st.EditIdea(i.ID, func(x *store.Idea) error {
			if x.Status != store.IdeaFailed {
				return errors.New("only a failed idea can be retried")
			}
			x.Status, x.Error, x.SessionID, x.ResetAt = store.IdeaQueued, "", "", time.Now().Unix()
			return nil
		})
		s.kickIdeas()
		return err
	}
	return errors.New("unknown action")
}

// putAway saves or dismisses an idea from the Ideas page. On a proposal
// docket filed from an email, that takes back its go-ahead too: a build of
// it may only look as if it failed.
func (s *Server) putAway(i store.Idea, edit func(*store.Idea) error) error {
	it, ok, err := s.st.GetItem(i.ItemID)
	if err != nil {
		return err
	}
	if ok && emailProposal(it, i) {
		return s.callOff(i, edit)
	}
	_, err = s.st.EditIdea(i.ID, edit)
	return err
}

// tiedTo is the one machine an idea has to run on. It's empty if there
// isn't one, or if that machine is no longer in the config.
func (s *Server) tiedTo(i store.Idea) string {
	if _, ok := s.cfg.Machine(i.Want); !ok {
		return ""
	}
	return i.Want
}

// canRunAnywhere reports whether an idea is tied to one machine and no
// session for it has reported in. As with Try again, a start that never
// reported in is stopped when the idea is placed again.
func (s *Server) canRunAnywhere(i store.Idea) bool {
	switch i.Status {
	case store.IdeaQueued, store.IdeaWaiting, store.IdeaFailed:
		return s.tiedTo(i) != "" && i.SessionID == ""
	}
	return false
}

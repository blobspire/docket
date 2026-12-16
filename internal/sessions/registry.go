package sessions

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/blobspire/docket/internal/config"
	"github.com/blobspire/docket/internal/procs"
)

// Agent CLIs other than Claude Code keep no registry of their running
// sessions that docket can read, so docket's hooks keep one for them in
// ~/.docket/sessions/<session id>.json, in the shape of Live.

// hookParent is where the search for a hook's agent process starts.
var hookParent = os.Getppid

// RegistryDir is where docket's own session registry lives.
func RegistryDir() string { return filepath.Join(config.Home(), "sessions") }

// Register records a running session of agent (codex) as status (busy,
// idle, waiting), its process found among the hook's ancestors. A session
// whose process can't be found isn't recorded.
func Register(agent, id, cwd, status, tmux string) error {
	if !idOK.MatchString(id) {
		return errors.New("bad session id")
	}
	p := filepath.Join(RegistryDir(), id+".json")
	var l Live
	if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &l) == nil && l.PID > 0 && alive(l.PID) {
		if l.Status == status && l.Cwd == cwd && l.Tmux == tmux {
			return nil // nothing new: the hot path writes nothing
		}
	} else {
		l = Live{ID: id, Agent: agent, Kind: "interactive"}
		l.PID, _ = procs.Nearest(hookParent(), 6, agent)
		if l.PID <= 0 {
			return errors.New("no " + agent + " process found")
		}
		l.Started = started(l.PID)
	}
	l.Cwd, l.Status, l.Tmux, l.Updated = cwd, status, tmux, time.Now().UnixMilli()
	b, _ := json.Marshal(l)
	if err := os.MkdirAll(RegistryDir(), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp" + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Unregister forgets a session that ended.
func Unregister(id string) {
	if idOK.MatchString(id) {
		os.Remove(filepath.Join(RegistryDir(), id+".json"))
		os.Remove(filepath.Join(RegistryDir(), id+".headless"))
	}
}

// Headless reports a session of agent that runs a one-off job (`codex
// exec` from a script or another agent), not an interactive session: its
// process has no terminal, or its subcommand is exec. Judged once and
// remembered.
func Headless(agent, id string) bool {
	if !idOK.MatchString(id) {
		return false
	}
	mark := filepath.Join(RegistryDir(), id+".headless")
	// The job that was judged is still running: the same answer. (A thread
	// a job ran can be resumed later in a terminal: judged again then.)
	if b, err := os.ReadFile(mark); err == nil {
		if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 0 && alive(pid) {
			return true
		}
		os.Remove(mark)
	}
	if _, err := os.Stat(filepath.Join(RegistryDir(), id+".json")); err == nil {
		return false
	}
	pid, _ := procs.Nearest(hookParent(), 6, agent)
	if pid <= 0 {
		return false
	}
	out, err := exec.Command("ps", "-o", "tty=,args=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false
	}
	f := strings.Fields(string(out))
	if len(f) < 2 {
		return false
	}
	noTTY := f[0] == "?" || f[0] == "??" || f[0] == "-"
	if sub := subcommand(f[2:]); sub == "app-server" {
		return false // the desktop app or an editor's: a person's threads, with no terminal
	} else if !noTTY && sub != "exec" && sub != "e" && sub != "review" {
		return false
	}
	os.MkdirAll(RegistryDir(), 0o700)
	os.WriteFile(mark, []byte(strconv.Itoa(pid)), 0o600)
	return true
}

// jobCommand reports a Codex command line (its arguments) that runs a job,
// not a conversation: its subcommand is exec (or e) or review.
func jobCommand(args []string) bool {
	s := subcommand(args)
	return s == "exec" || s == "e" || s == "review"
}

// subcommand is the first argument of a Codex command line that isn't an
// option or an option's value: its subcommand, or its prompt.
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return ""
		case strings.HasPrefix(a, "-"):
			if codexValueFlags[a] {
				i++ // its value
			}
		default:
			return a
		}
	}
	return ""
}

// codexValueFlags are Codex's options that take a separate value.
var codexValueFlags = map[string]bool{
	"-c": true, "--config": true, "-m": true, "--model": true, "-p": true, "--profile": true,
	"-s": true, "--sandbox": true, "-a": true, "--ask-for-approval": true, "-C": true, "--cd": true,
	"-i": true, "--image": true, "--add-dir": true, "--local-provider": true, "--enable": true, "--disable": true,
}

// listOwn returns the sessions in docket's own registry whose process is
// still alive, and forgets the rest.
func listOwn() []Live {
	ents, _ := os.ReadDir(RegistryDir())
	var out []Live
	for _, e := range ents {
		p := filepath.Join(RegistryDir(), e.Name())
		if strings.HasSuffix(e.Name(), ".headless") {
			if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > 7*24*time.Hour {
				os.Remove(p) // a one-off job long over
			}
			continue
		}
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var l Live
		if json.Unmarshal(b, &l) != nil || l.ID+".json" != e.Name() || !idOK.MatchString(l.ID) ||
			l.Agent == "" || l.Agent == "claude" || l.PID <= 0 || !alive(l.PID) ||
			!procs.Is(procs.Comm(l.PID), l.Agent) || (l.Started != "" && l.Started != started(l.PID)) {
			os.Remove(p) // exited (or its pid went to another program)
			continue
		}
		out = append(out, l)
	}
	return out
}

// started is when a process started, as ps says: with its pid, it names
// the process, as a pid alone doesn't once it's reused.
func started(pid int) string {
	c := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	// The same text whoever asks: a hook in a terminal's locale and time
	// zone, or docket sync under launchd's.
	c.Env = append(os.Environ(), "LC_ALL=C", "LANG=C", "TZ=UTC")
	out, err := c.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

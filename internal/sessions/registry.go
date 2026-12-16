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
		l = Live{ID: id, Agent: agent, Kind: "interactive", PID: ancestor(agent, hookParent(), 6)}
		if l.PID <= 0 {
			return errors.New("no " + agent + " process found")
		}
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
	if _, err := os.Stat(mark); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(RegistryDir(), id+".json")); err == nil {
		return false
	}
	pid := ancestor(agent, hookParent(), 6)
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
	if !noTTY && (len(f) < 3 || f[2] != "exec") {
		return false
	}
	os.MkdirAll(RegistryDir(), 0o700)
	os.WriteFile(mark, nil, 0o600)
	return true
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
		if json.Unmarshal(b, &l) != nil || !idOK.MatchString(l.ID) || l.PID <= 0 || !alive(l.PID) || !strings.Contains(strings.ToLower(comm(l.PID)), l.Agent) {
			os.Remove(p) // exited (or its pid went to another program)
			continue
		}
		out = append(out, l)
	}
	return out
}

// ancestor is the nearest process up to n levels above pid whose command
// names agent (a hook runs under the agent, perhaps through a shell).
func ancestor(agent string, pid, n int) int {
	for ; pid > 1 && n > 0; n-- {
		if strings.Contains(strings.ToLower(filepath.Base(comm(pid))), agent) {
			return pid
		}
		out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
		if err != nil {
			return 0
		}
		pid, _ = strconv.Atoi(strings.TrimSpace(string(out)))
	}
	return 0
}

func comm(pid int) string {
	out, err := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

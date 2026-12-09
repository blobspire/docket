package sessions

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Claude Code asks once per folder whether to trust it, before a session can
// do anything. A session docket starts in a folder Claude hasn't trusted yet
// waits on that screen, detached, until someone answers. docket never answers
// it on its own: it shows the human the folder, and answers only when they tap
// Trust the folder.

// Peek is what an idea session's pane shows right now.
type Peek struct {
	State string `json:"state"`         // "gone", "trust" (waiting for the folder to be trusted) or "running"
	Dir   string `json:"dir,omitempty"` // with "trust": the folder Claude is asking about
}

const (
	trustYes     = "Yes, I trust this folder"
	trustNo      = "No, exit"
	trustAsk     = "Accessing workspace:"
	trustConfirm = "Enter to confirm"
)

// PeekRun reports what the tmux session docket started for an idea shows.
func PeekRun(name string) (Peek, error) {
	if !runOK.MatchString(name) {
		return Peek{}, fmt.Errorf("docket only looks at the sessions it started for ideas, not %q", name)
	}
	if exec.Command(Tmux(), "has-session", "-t", "="+name).Run() != nil {
		return Peek{State: "gone"}, nil
	}
	screen, err := tmux("capture-pane", "-p", "-t", "="+name+":")
	if err != nil {
		return Peek{}, err
	}
	if dir, ok := trustScreen(screen); ok {
		return Peek{State: "trust", Dir: dir}, nil
	}
	return Peek{State: "running"}, nil
}

// TrustRun answers the trust screen in an idea session's pane with "Yes, I
// trust this folder", but only when that screen is showing and it asks about
// dir, the folder docket started the session in. It never presses Enter on
// any other choice.
func TrustRun(name, dir, home string) error {
	if !runOK.MatchString(name) {
		return fmt.Errorf("docket only answers for the sessions it started for ideas, not %q", name)
	}
	if strings.HasPrefix(dir, "~/") {
		dir = filepath.Join(home, dir[2:])
	}
	p, err := PeekRun(name)
	if err != nil {
		return err
	}
	switch {
	case p.State == "gone":
		return errors.New("the session isn't running any more; Try again starts a new one")
	case p.State != "trust":
		return nil // already past it (answered in the terminal, or by an earlier tap)
	case !sameDir(p.Dir, dir):
		return fmt.Errorf("Claude is asking about %s, not %s; answer it in the terminal (tmux attach -t %s)", p.Dir, dir, name)
	}
	target := "=" + name + ":"
	for i := 0; i < 3; i++ {
		screen, err := tmux("capture-pane", "-p", "-t", target)
		if err != nil {
			return err
		}
		if _, ok := trustScreen(screen); !ok {
			return nil
		}
		switch trustChoice(screen) {
		case trustYes:
			if _, err := tmux("send-keys", "-t", target, "Enter"); err != nil {
				return err
			}
			return waitPastTrust(target)
		case trustNo:
			if _, err := tmux("send-keys", "-t", target, "Down"); err != nil {
				return err
			}
			time.Sleep(300 * time.Millisecond)
		default:
			return fmt.Errorf("couldn't tell which choice is selected; answer it in the terminal (tmux attach -t %s)", name)
		}
	}
	return fmt.Errorf("couldn't select %q; answer it in the terminal (tmux attach -t %s)", trustYes, name)
}

func waitPastTrust(target string) error {
	for i := 0; i < 20; i++ {
		time.Sleep(250 * time.Millisecond)
		screen, err := tmux("capture-pane", "-p", "-t", target)
		if err != nil {
			return nil // the pane went away: nothing left to answer
		}
		if _, ok := trustScreen(screen); !ok {
			return nil
		}
	}
	return errors.New("Claude still shows the trust question; answer it in the terminal")
}

// trustScreen reports whether a captured pane shows Claude Code's folder
// trust question, and the folder it asks about.
func trustScreen(screen string) (string, bool) {
	if !strings.Contains(screen, trustYes) || !strings.Contains(screen, trustNo) || !strings.Contains(screen, trustConfirm) {
		return "", false
	}
	lines := strings.Split(screen, "\n")
	for i, l := range lines {
		if !strings.Contains(l, trustAsk) {
			continue
		}
		for _, next := range lines[i+1:] {
			if t := strings.TrimSpace(next); t != "" {
				return t, true
			}
		}
	}
	return "", true
}

// trustChoice is the choice the cursor (❯) is on.
func trustChoice(screen string) string {
	for _, l := range strings.Split(screen, "\n") {
		t := strings.TrimSpace(l)
		if !strings.HasPrefix(t, "❯") {
			continue
		}
		switch strings.TrimSpace(strings.TrimPrefix(t, "❯")) {
		case trustYes:
			return trustYes
		case trustNo:
			return trustNo
		}
	}
	return ""
}

func sameDir(a, b string) bool {
	clean := func(p string) string {
		p = filepath.Clean(p)
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = r
		}
		return p
	}
	return a != "" && b != "" && clean(a) == clean(b)
}

// Runs lists the tmux sessions docket started for ideas on this machine.
func Runs() []string {
	out, err := exec.Command(Tmux(), "list-sessions", "-F", "#{session_name}").Output()
	if err != nil {
		return nil
	}
	var names []string
	for _, n := range strings.Fields(string(out)) {
		if runOK.MatchString(n) {
			names = append(names, n)
		}
	}
	return names
}

// TrustBlocked lists the idea sessions on this machine that wait on the
// folder trust question, by tmux session name, with the folder each asks
// about.
func TrustBlocked() map[string]string {
	var out map[string]string
	for _, n := range Runs() {
		if p, err := PeekRun(n); err == nil && p.State == "trust" {
			if out == nil {
				out = map[string]string{}
			}
			out[n] = p.Dir
		}
	}
	return out
}

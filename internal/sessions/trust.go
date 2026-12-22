package sessions

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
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

var (
	downWait      = 15 * time.Second // how long a Down may take to show (tests shorten it)
	downForgotten = 2 * time.Minute  // a Down never seen to land this long ago was lost
)

// GoneMsg starts the reasons that mean the session itself is gone: only
// Try again helps.
const GoneMsg = "the session isn't running any more"

// Gone reports whether a TrustRun error means the session is gone.
func Gone(msg string) bool {
	return strings.Contains(msg, GoneMsg) || strings.Contains(msg, "the session exited after the answer")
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
		return Peek{}, fmt.Errorf("docket only looks at the sessions it started (for ideas and questions), not %q", name)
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
		return fmt.Errorf("docket only answers for the sessions it started (for ideas and questions), not %q", name)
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
		return errors.New(GoneMsg + "; Try again starts a new one")
	case p.State != "trust":
		return nil // already past it (answered in the terminal, or by an earlier tap)
	case !sameDir(p.Dir, dir):
		return fmt.Errorf("Claude is asking about %s, not %s; answer it in the terminal (tmux attach -t %s)", p.Dir, dir, name)
	}
	// One answer at a time per session: two would move the cursor in turn.
	lockDir := filepath.Join(home, ".docket", "run")
	os.MkdirAll(lockDir, 0o700)
	lock, err := os.OpenFile(filepath.Join(lockDir, name+".trust.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("docket is already answering it")
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	target := "=" + name + ":"
	look := func() (choice string, asking bool, err error) {
		screen, err := tmux("capture-pane", "-p", "-t", target)
		if err != nil {
			return "", false, err
		}
		if _, ok := trustScreen(screen); !ok {
			return "", false, nil
		}
		return trustChoice(screen), true, nil
	}
	choice, asking, err := look()
	if err != nil || !asking {
		return err
	}
	if choice == trustNo {
		// The cursor wraps, so Down is pressed once and only once: a
		// second press before Claude redraws would land back on No. A
		// Down an earlier try pressed and never saw land counts too.
		marker := filepath.Join(lockDir, name+".trust.down")
		if info, err := os.Stat(marker); err != nil || time.Since(info.ModTime()) > downForgotten {
			if _, err := tmux("send-keys", "-t", target, "Down"); err != nil {
				return err
			}
			os.WriteFile(marker, nil, 0o600)
		}
		for start := time.Now(); choice == trustNo && time.Since(start) < downWait; {
			time.Sleep(100 * time.Millisecond)
			if choice, asking, err = look(); err != nil || !asking {
				return errors.New("the question changed before it was answered; look at the terminal (tmux attach -t " + name + ")")
			}
		}
		if choice == trustNo {
			return fmt.Errorf("Claude didn't move to %q; answer it in the terminal (tmux attach -t %s)", trustYes, name)
		}
		os.Remove(marker) // it landed
	}
	if choice != trustYes {
		return fmt.Errorf("couldn't tell which choice is selected; answer it in the terminal (tmux attach -t %s)", name)
	}
	// Look once more right before Enter: it must still be on Yes.
	if choice, asking, err = look(); err != nil || !asking || choice != trustYes {
		return fmt.Errorf("the selection moved; answer it in the terminal (tmux attach -t %s)", name)
	}
	if _, err := tmux("send-keys", "-t", target, "Enter"); err != nil {
		return err
	}
	return waitPastTrust(target)
}

func waitPastTrust(target string) error {
	for i := 0; i < 20; i++ {
		time.Sleep(250 * time.Millisecond)
		screen, err := tmux("capture-pane", "-p", "-t", target)
		if err != nil {
			// Saying yes leaves Claude running: a pane that went away
			// means Claude exited instead.
			return errors.New("the session exited after the answer; Try again")
		}
		if _, ok := trustScreen(screen); !ok {
			return nil
		}
	}
	return errors.New("Claude still shows the trust question; answer it in the terminal")
}

// trustScreen reports whether a captured pane shows Claude Code's folder
// trust question, and the folder it asks about. The wording is matched
// without regard to case: Claude Code 2.1.341 lowercased "Enter to confirm".
func trustScreen(screen string) (string, bool) {
	low := strings.ToLower(screen)
	if !strings.Contains(low, strings.ToLower(trustYes)) || !strings.Contains(low, strings.ToLower(trustNo)) ||
		!strings.Contains(low, strings.ToLower(trustConfirm)) {
		return "", false
	}
	lines := strings.Split(screen, "\n")
	for i, l := range lines {
		if !strings.Contains(strings.ToLower(l), strings.ToLower(trustAsk)) {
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
		switch c := strings.TrimSpace(strings.TrimPrefix(t, "❯")); {
		case strings.EqualFold(c, trustYes):
			return trustYes
		case strings.EqualFold(c, trustNo):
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

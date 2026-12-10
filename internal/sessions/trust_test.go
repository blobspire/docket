package sessions

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What Claude Code 2.1.340 draws, captured from a real pane.
const realTrustScreen = `────────────────────────────────────────────────────────────────────────────────
 Accessing workspace:

 /home/cole/code/git/docket

 Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known open source project, or work from your team). If not, take a moment to review what's in this
 folder first.

 Claude Code'll be able to read, edit, and execute files here.

 Security guide

 ❯ No, exit
   Yes, I trust this folder

 Enter to confirm · Esc to cancel
`

func TestTrustScreenIsRecognised(t *testing.T) {
	dir, ok := trustScreen(realTrustScreen)
	if !ok || dir != "/home/cole/code/git/docket" {
		t.Fatalf("trustScreen = %q, %v", dir, ok)
	}
	if c := trustChoice(realTrustScreen); c != trustNo {
		t.Fatalf("choice = %q", c)
	}
	moved := strings.Replace(strings.Replace(realTrustScreen, "❯ No, exit", "  No, exit", 1), "  Yes, I trust", "❯ Yes, I trust", 1)
	if c := trustChoice(moved); c != trustYes {
		t.Fatalf("choice after Down = %q", c)
	}
	// Claude Code 2.1.341 writes the hint in lowercase.
	lower := strings.Replace(realTrustScreen, "Enter to confirm · Esc to cancel", "enter to confirm · esc to cancel", 1)
	if dir, ok := trustScreen(lower); !ok || dir != "/home/cole/code/git/docket" || trustChoice(lower) != trustNo {
		t.Fatalf("2.1.341's screen: %q, %v", dir, ok)
	}
	for _, s := range []string{
		"❯ \n  ⏵⏵ auto mode on",                       // a running session
		"I'll check whether Yes, I trust this folder", // words in a conversation
	} {
		if _, ok := trustScreen(s); ok {
			t.Fatalf("not a trust screen: %q", s)
		}
	}
}

// fakeTrust stands in for the question in a test pane: arrow keys move the
// cursor (wrapping, and redrawing after an optional delay), Enter writes the
// chosen line to a file.
const fakeTrust = `import os, sys, tty, time
dir, out = sys.argv[1], sys.argv[2]
delay = float(sys.argv[3]) if len(sys.argv) > 3 else 0
choices = ["No, exit", "Yes, I trust this folder"]
cur = 0
def draw():
    sys.stdout.write("\x1b[2J\x1b[H")
    sys.stdout.write(" Accessing workspace:\r\n\r\n " + dir + "\r\n\r\n Quick safety check\r\n\r\n")
    for i, c in enumerate(choices):
        sys.stdout.write((" ❯ " if i == cur else "   ") + c + "\r\n")
    sys.stdout.write("\r\n Enter to confirm · Esc to cancel\r\n")
    sys.stdout.flush()
fd = sys.stdin.fileno()
tty.setraw(fd)
draw()
while True:
    ch = os.read(fd, 1)
    if ch == b"\x1b":
        seq = os.read(fd, 2)
        if seq == b"[B": cur = (cur + 1) % 2  # the cursor wraps, as Claude's does
        if seq == b"[A": cur = (cur - 1) % 2
        time.sleep(delay)
        draw()
    elif ch in (b"\r", b"\n"):
        open(out, "w").write(choices[cur])
        sys.stdout.write("\x1b[2J\x1b[H❯ \r\n")
        sys.stdout.flush()
        time.sleep(60)
`

func TestTrustRunPicksYesOnlyForItsFolder(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	// The test's panes live on a tmux server of their own, and only the
	// sessions it made are ever removed.
	sock, err := os.MkdirTemp("/tmp", "dkt")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", sock)
	t.Setenv("TMUX", "")
	var made []string
	t.Cleanup(func() {
		for _, n := range made {
			exec.Command(Tmux(), "kill-session", "-t", "="+n).Run()
		}
		os.RemoveAll(sock)
	})

	work := t.TempDir()
	script := filepath.Join(work, "fake.py")
	os.WriteFile(script, []byte(fakeTrust), 0o600)
	home := t.TempDir()
	open := func(name, dir string, delay ...string) string {
		answer := filepath.Join(work, name+".answer")
		args := append([]string{"new-session", "-d", "-s", name, "-x", "200", "-y", "50", py, script, dir, answer}, delay...)
		if out, err := exec.Command(Tmux(), args...).CombinedOutput(); err != nil {
			t.Fatalf("tmux: %v %s", err, out)
		}
		made = append(made, name)
		for i := 0; i < 50; i++ {
			if p, _ := PeekRun(name); p.State == "trust" {
				return answer
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("%s never showed the question", name)
		return ""
	}
	name := fmt.Sprintf("idea-t%07d-1", os.Getpid()%10000000)
	folder := t.TempDir()
	answer := open(name, folder)
	if p, _ := PeekRun(name); p.Dir != folder {
		t.Fatalf("peek = %+v", p)
	}

	// Another folder than the one docket started it in: no key is pressed.
	if err := TrustRun(name, "/somewhere/else", home); err == nil || !strings.Contains(err.Error(), "/somewhere/else") {
		t.Fatalf("TrustRun for another folder = %v", err)
	}
	if _, err := os.Stat(answer); err == nil {
		t.Fatal("answered for a folder it wasn't asked about")
	}
	// Not a session docket started for an idea: refused.
	if err := TrustRun("cole-work", folder, home); err == nil {
		t.Fatal("TrustRun touched a session docket didn't start")
	}

	if err := TrustRun(name, folder, home); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(answer); string(got) != trustYes {
		t.Fatalf("answered %q", got)
	}
	if p, _ := PeekRun(name); p.State != "running" {
		t.Fatalf("after the answer: %+v", p)
	}
	if err := TrustRun(name, folder, home); err != nil {
		t.Fatalf("a second tap is harmless: %v", err)
	}

	// Claude slow to redraw (a loaded machine, a laptop just awake): one
	// Down only, never a second that would wrap back to No.
	slow := fmt.Sprintf("idea-s%07d-3", os.Getpid()%10000000)
	slowAnswer := open(slow, folder, "0.6")
	if err := TrustRun(slow, folder, home); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(slowAnswer); string(got) != trustYes {
		t.Fatalf("slow redraw answered %q", got)
	}

	// Claude slower than docket waits: the try gives up without pressing
	// Enter, and a tap right after never presses a second Down (it would
	// wrap back to No); it answers once the first Down shows.
	downWait = time.Second
	defer func() { downWait = 15 * time.Second }()
	lag := fmt.Sprintf("idea-l%07d-4", os.Getpid()%10000000)
	lagAnswer := open(lag, folder, "1.6")
	if err := TrustRun(lag, folder, home); err == nil {
		t.Fatal("the first try should give up waiting")
	}
	if _, err := os.Stat(lagAnswer); err == nil {
		t.Fatal("the first try answered")
	}
	if err := TrustRun(lag, folder, home); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second) // anything still queued in the pane lands
	if got, _ := os.ReadFile(lagAnswer); string(got) != trustYes {
		t.Fatalf("lagging Claude answered %q", got)
	}

	// TrustBlocked lists what still waits; a gone session says so.
	other := fmt.Sprintf("idea-u%07d-2", os.Getpid()%10000000)
	open(other, folder)
	if b := TrustBlocked(); b[other] != folder || len(b) != 1 {
		t.Fatalf("TrustBlocked = %v", b)
	}
	exec.Command(Tmux(), "kill-session", "-t", "="+other).Run()
	if p, _ := PeekRun(other); p.State != "gone" {
		t.Fatalf("peek of a gone session = %+v", p)
	}
	if err := TrustRun(other, folder, home); err == nil {
		t.Fatal("answering a gone session should say it's gone")
	}
}

// CheckTmux reads tmux's answer outside tmux and without a UTF-8 locale, as
// `docket sync` runs under launchd: tmux then printed a tab in a format as
// "_", which made every check fail on a Mac.
func TestCheckTmuxReadsThePane(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	t.Setenv("LC_ALL", "C")
	t.Setenv("LC_CTYPE", "C")
	t.Setenv("LANG", "C")
	t.Setenv("TMUX", "")
	os.Unsetenv("TMUX") // even an empty TMUX makes tmux assume UTF-8
	sock, err := os.MkdirTemp("/tmp", "dkt")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", sock)
	name := fmt.Sprintf("idea-c%07d-1", os.Getpid()%10000000)
	t.Cleanup(func() { exec.Command(Tmux(), "kill-session", "-t", "="+name).Run(); os.RemoveAll(sock) })
	if out, err := exec.Command(Tmux(), "new-session", "-d", "-s", name, "sleep", "60").CombinedOutput(); err != nil {
		t.Fatalf("tmux: %v %s", err, out)
	}
	pane, err := tmux("display-message", "-p", "-t", "="+name+":", "#{pane_id}")
	if err != nil {
		t.Fatal(err)
	}
	err = CheckTmux(strings.TrimSpace(pane))
	if err == nil || !strings.Contains(err.Error(), "isn't running Claude Code") {
		t.Fatalf("CheckTmux on a pane running sleep = %v", err)
	}
}

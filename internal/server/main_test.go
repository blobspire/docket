package server

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/testguard"
)

// No test may run the real claude, codex, opencode, tmux, ssh or systemctl:
// to the code under test they aren't installed, and a test that wants one
// gives it a fake.
func TestMain(m *testing.M) { os.Exit(testguard.Main(m)) }

// Where docket looks for the programs it runs, a test finds none of the real
// ones: not the router's claude that sending an idea reaches, not tmux on its
// own socket folder, not ssh.
func TestTestsCantReachTheRealPrograms(t *testing.T) {
	e := newEnv(t, "")
	if c := e.s.chiefDefaults().Claude; c != "claude" {
		t.Errorf("the router's claude is %q", c)
	}
	for _, p := range testguard.Blocked {
		if found, err := exec.LookPath(p); err == nil {
			t.Errorf("%s is on PATH: %s", p, found)
		}
	}
	if b := sessions.OpenCodeBin(); b != "" {
		t.Errorf("opencode is %q", b)
	}
	if !strings.HasPrefix(os.Getenv("TMUX_TMPDIR"), os.TempDir()) || os.Getenv("TMUX") != "" {
		t.Errorf("tmux would use the person's server: TMUX_TMPDIR=%q TMUX=%q", os.Getenv("TMUX_TMPDIR"), os.Getenv("TMUX"))
	}
	if home, _ := os.UserHomeDir(); !strings.HasPrefix(home, os.TempDir()) {
		t.Errorf("HOME is %q", home)
	}
}

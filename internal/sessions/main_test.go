package sessions

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/blobspire/docket/internal/testguard"
)

// No test here may run the real claude, codex, opencode, tmux or ssh: to the
// code under test they aren't installed.
func TestMain(m *testing.M) { os.Exit(testguard.Main(m)) }

// useRealTmux lets a test drive the real tmux, on a server of its own (the
// test sets TMUX_TMPDIR), or skips it where there's none.
func useRealTmux(t *testing.T) {
	t.Helper()
	p := testguard.Real("tmux")
	if p == "" {
		t.Skip("no tmux")
	}
	dir := t.TempDir()
	if err := os.Symlink(p, filepath.Join(dir, "tmux")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

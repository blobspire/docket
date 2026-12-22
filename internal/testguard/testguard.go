// Package testguard keeps tests from running the real agent CLIs, tmux, ssh
// or systemctl. A test package calls it from TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(testguard.Main(m)) }
//
// Main replaces PATH with a folder of links to every program on it except
// those, points HOME at an empty folder (so ~/.local/bin/claude and the like
// aren't found either) and gives tmux a socket folder of its own, then runs
// the tests. To the code under test these programs simply aren't installed;
// a test that wants one installs a fake first.
package testguard

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// Blocked are the programs no test may run for real.
var Blocked = []string{"claude", "codex", "opencode", "tmux", "ssh", "scp", "sftp", "systemctl", "docket"}

var (
	dir  string
	real = map[string]string{}
)

// Dir is the folder PATH is, once Main has run.
func Dir() string { return filepath.Join(dir, "bin") }

// Real is where a blocked program was on PATH before Main hid it, or "". A
// test that drives it deliberately, on a tmux server of its own say, uses
// this.
func Real(name string) string { return real[name] }

// Main installs the guard, runs the tests and returns their exit code.
func Main(m interface{ Run() int }) int {
	d, err := os.MkdirTemp("", "testguard-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "testguard:", err)
		return 1
	}
	dir = d
	defer os.RemoveAll(d)
	if err := install(d); err != nil {
		fmt.Fprintln(os.Stderr, "testguard:", err)
		return 1
	}
	return m.Run()
}

func install(d string) error {
	bin, home, sock := filepath.Join(d, "bin"), filepath.Join(d, "home"), filepath.Join(d, "tmux")
	for _, p := range []string{bin, home, sock} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			return err
		}
	}
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		ents, _ := os.ReadDir(p)
		for _, e := range ents {
			name := e.Name()
			full := filepath.Join(p, name)
			if slices.Contains(Blocked, name) {
				if real[name] == "" && executable(full) {
					real[name] = full
				}
				continue
			}
			if _, err := os.Lstat(filepath.Join(bin, name)); err == nil || !executable(full) {
				continue // an earlier folder's comes first, as on PATH
			}
			os.Symlink(full, filepath.Join(bin, name))
		}
	}
	os.Setenv("PATH", bin)
	os.Setenv("HOME", home)
	os.Setenv("TMUX_TMPDIR", sock)
	os.Unsetenv("TMUX")
	return nil
}

func executable(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

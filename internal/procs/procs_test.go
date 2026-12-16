package procs

import (
	"os"
	"testing"
)

func TestIs(t *testing.T) {
	for _, c := range []struct {
		comm, name string
		want       bool
	}{
		{"/Users/x/Library/claude.app/Contents/MacOS/claude", "claude", true},
		{"codex", "codex", true},
		{"/opt/codex/codex-aarch64-apple-darwin", "codex", true},
		{"opencode", "opencode", true},
		{"/Applications/Claude.app/Contents/MacOS/Claude", "claude", true},
		{"codexbar", "codex", false},
		{"zsh", "claude", false},
		{"", "codex", false},
	} {
		if got := Is(c.comm, c.name); got != c.want {
			t.Errorf("Is(%q, %q) = %v", c.comm, c.name, got)
		}
	}
}

func TestNearestFindsItself(t *testing.T) {
	me := Comm(os.Getpid())
	if me == "" {
		t.Skip("no ps")
	}
	name := "procs.test"
	if pid, got := Nearest(os.Getpid(), 3, "no-such", name); pid != os.Getpid() || got != name {
		t.Fatalf("Nearest = %d %q (comm %q)", pid, got, me)
	}
	if pid, _ := Nearest(os.Getpid(), 8, "no-such-program"); pid != 0 {
		t.Fatal("found a program that isn't running")
	}
}

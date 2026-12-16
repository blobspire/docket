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

func TestNpmCLI(t *testing.T) {
	names := []string{"claude", "codex", "opencode"}
	for args, want := range map[string]string{
		"node /usr/lib/node_modules/@anthropic-ai/claude-code/cli.js":        "claude",
		"node --no-warnings /x/node_modules/@openai/codex/bin/codex.js exec": "codex",
		"bun /x/node_modules/opencode-ai/bin/opencode":                       "opencode",
		"node /Users/x/opencode-notes/server.js":                             "",
		"node /Users/x/proj/server.js --cfg=/etc/codex.json":                 "",
		"node /private/tmp/claude-501/x/server.js":                           "",
		"node": "",
	} {
		if got := npmCLI(args, names); got != want {
			t.Errorf("%q: %q", args, got)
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

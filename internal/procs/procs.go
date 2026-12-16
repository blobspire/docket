// Package procs reads the process tree, through ps (macOS and Linux alike).
package procs

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Comm is the command a process runs ("" if it's gone).
func Comm(pid int) string {
	out, err := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Parent is a process's parent (0 if it's gone).
func Parent(pid int) int {
	out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	p, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return p
}

// Is reports whether comm runs the program name: its base name is name,
// perhaps with a suffix (codex-aarch64-apple-darwin), case ignored.
func Is(comm, name string) bool {
	b := strings.ToLower(filepath.Base(comm))
	return b == name || strings.HasPrefix(b, name+"-") || strings.HasPrefix(b, name+".")
}

// Nearest is the nearest process at or above pid, up to n levels, that runs
// one of names, and which one: (0, "") if none does.
func Nearest(pid, n int, names ...string) (int, string) {
	for ; pid > 1 && n > 0; n-- {
		c := Comm(pid)
		for _, name := range names {
			if Is(c, name) {
				return pid, name
			}
		}
		// A CLI installed with npm runs as node, its script in its package
		// (…/@anthropic-ai/claude-code/cli.js).
		if Is(c, "node") || Is(c, "bun") {
			if name := npmCLI(Args(pid), names); name != "" {
				return pid, name
			}
		}
		pid = Parent(pid)
	}
	return 0, ""
}

// npmPackages are the npm packages the agent CLIs come in.
var npmPackages = map[string]string{
	"claude":   "/@anthropic-ai/claude-code/",
	"codex":    "/@openai/codex/",
	"opencode": "/opencode-ai/",
}

// npmCLI is which of names a node command line runs: its script (the first
// argument that isn't an option) is in that CLI's npm package.
func npmCLI(args string, names []string) string {
	f := strings.Fields(args)
	for _, a := range f[min(1, len(f)):] {
		if strings.HasPrefix(a, "-") {
			continue
		}
		for _, name := range names {
			if p := npmPackages[name]; p != "" && strings.Contains(a, p) {
				return name
			}
		}
		return ""
	}
	return ""
}

// Args is a process's command line ("" if it's gone).
func Args(pid int) string {
	out, err := exec.Command("ps", "-o", "args=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

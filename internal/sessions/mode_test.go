package sessions

import (
	"strings"
	"testing"
)

// A resumed session runs in the mode it's told to, whatever its other flags
// say, and keeps those.
func TestInMode(t *testing.T) {
	for in, want := range map[string]string{
		"":                                      "--permission-mode plan",
		"--permission-mode auto --model x":      "--permission-mode plan --model x",
		"--model x --permission-mode=auto":      "--permission-mode plan --model x",
		"--model x --permission-mode":           "--permission-mode plan --model x",
		"--dangerously-skip-permissions -v":     "--permission-mode plan -v",
		"--allow-dangerously-skip-permissions":  "--permission-mode plan",
		"--add-dir /srv/permission-mode --fast": "--permission-mode plan --add-dir /srv/permission-mode --fast",
	} {
		if got := strings.Join(inMode(strings.Fields(in), "plan"), " "); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if err := Resume("claude", "0123456789", "/", "x", "", "bypassPermissions", "p", "/", nil); err == nil || !strings.Contains(err.Error(), "permission mode") {
		t.Errorf("a mode that turns the checks off: %v", err)
	}
}

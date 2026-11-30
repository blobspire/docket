package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A session is stopped "only if it's idle" by what's true on its machine
// when it's stopped, not by what the server last heard.
func TestStopIdleLeavesASessionInUse(t *testing.T) {
	const name, id = "help-abcdefgh-1", "sid-12345678"
	for what, c := range map[string]struct {
		status    string // in Claude Code's registry ("-": not there)
		changed   time.Duration
		watched   bool
		wantsBusy bool
	}{
		"idle":                          {"idle", time.Hour, false, false},
		"working":                       {"busy", time.Hour, false, true},
		"waiting for someone":           {"waiting", time.Hour, false, true},
		"something new":                 {"compacting", time.Hour, false, true},
		"no status, quiet":              {"", time.Hour, false, false},
		"no status, just active":        {"", time.Minute, false, true},
		"idle, but just active":         {"idle", time.Minute, false, true},
		"being watched":                 {"idle", time.Hour, true, true},
		"Claude Code has ended":         {"-", time.Hour, false, false},
		"not listed, but still writing": {"-", time.Minute, false, true},
	} {
		t.Run(strings.ReplaceAll(what, " ", "-"), func(t *testing.T) {
			conf, bin := t.TempDir(), t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", conf)
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			clients := ""
			if c.watched {
				clients = "/dev/ttys001: help-abcdefgh-1"
			}
			os.WriteFile(filepath.Join(bin, "tmux"), []byte(fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %s/log\ncase $1 in list-clients) printf '%%s' '%s';; esac\n", bin, clients)), 0o755)
			os.MkdirAll(filepath.Join(conf, "sessions"), 0o755)
			if c.status != "-" {
				os.WriteFile(filepath.Join(conf, "sessions", "1.json"), []byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"status":%q}`, os.Getpid(), id, c.status)), 0o644)
			}
			log := filepath.Join(conf, "projects", "-w", id+".jsonl")
			os.MkdirAll(filepath.Dir(log), 0o755)
			os.WriteFile(log, []byte("{}"), 0o644)
			at := time.Now().Add(-c.changed)
			os.Chtimes(log, at, at)

			busy, err := StopIdle(name, id)
			ran, _ := os.ReadFile(filepath.Join(bin, "log"))
			if killed := strings.Contains(string(ran), "kill-session -t ="+name); err != nil || busy != c.wantsBusy || killed == busy {
				t.Fatalf("busy %v, stopped %v, %v", busy, killed, err)
			}
		})
	}
	for _, bad := range [][2]string{{"my-own-session", id}, {name, "../x"}, {"lead-site", id}} {
		if _, err := StopIdle(bad[0], bad[1]); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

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

// A session counts as gone only when tmux says it, or every session, isn't
// there. Any other error says nothing about it.
func TestStopTellsGoneFromAnError(t *testing.T) {
	for says, gone := range map[string]bool{
		"can't find session: help-abcdefgh-1":                                           true,
		"no server running on /tmp/tmux-1000/default":                                   true,
		"error connecting to /private/tmp/tmux-501/default (No such file or directory)": true,
		"error connecting to /tmp/tmux-1000/default (Connection refused)":               true,
		"error connecting to /tmp/tmux-1000/default (Permission denied)":                false,
		"protocol version mismatch (client 8, server 7)":                                false,
		"server exited unexpectedly":                                                    false,
		"":                                                                              false,
	} {
		bin := t.TempDir()
		t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
		os.WriteFile(filepath.Join(bin, "tmux"), []byte(fmt.Sprintf("#!/bin/sh\necho %q >&2\nexit 1\n", says)), 0o755)
		if err := Stop("help-abcdefgh-1"); (err == nil) != gone {
			t.Errorf("tmux says %q: %v", says, err)
		}
	}
}

// What's running under its name now is what's looked at, even if it's
// another Claude Code session by then (/clear makes one).
func TestStopIdleLooksAtWhatRunsThereNow(t *testing.T) {
	const name, id, now = "help-abcdefgh-1", "sid-12345678", "sid-87654321"
	for what, c := range map[string]struct {
		entry     string
		changed   time.Duration
		wantsBusy bool
	}{
		"busy, by its pane":      {`"tmux":"help-abcdefgh-1:@3.%7","status":"busy"`, time.Hour, true},
		"busy, by its name":      {`"name":"help-abcdefgh-1","status":"busy"`, time.Hour, true},
		"idle, but just active":  {`"tmux":"help-abcdefgh-1:@3.%7","status":"idle"`, time.Minute, true},
		"idle":                   {`"tmux":"help-abcdefgh-1:@3.%7","status":"idle"`, time.Hour, false},
		"busy, in another's run": {`"tmux":"help-abcdefgh-12:@3.%7","name":"help-abcdefgh-12","status":"busy"`, time.Minute, false},
	} {
		t.Run(strings.ReplaceAll(what, " ", "-"), func(t *testing.T) {
			conf, bin := t.TempDir(), t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", conf)
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
			os.MkdirAll(filepath.Join(conf, "sessions"), 0o755)
			os.WriteFile(filepath.Join(conf, "sessions", "1.json"), []byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,%s}`, os.Getpid(), now, c.entry)), 0o644)
			log := filepath.Join(conf, "projects", "-w", now+".jsonl")
			os.MkdirAll(filepath.Dir(log), 0o755)
			os.WriteFile(log, []byte("{}"), 0o644)
			at := time.Now().Add(-c.changed)
			os.Chtimes(log, at, at)
			if busy, err := StopIdle(name, id); err != nil || busy != c.wantsBusy {
				t.Fatalf("busy %v, %v", busy, err)
			}
		})
	}
}

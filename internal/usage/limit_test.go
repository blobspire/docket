package usage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// capLine is a usage-limit error as Claude Code 2.1.3xx writes it to the
// transcript (fields as seen on tealab, 2026-12-16; ids made up).
func capLine(resets int64, sidechain bool) string {
	return fmt.Sprintf(`{"parentUuid":"p1","isSidechain":%t,"type":"assistant","uuid":"u1","timestamp":"2026-12-16T09:13:33.512Z","requestId":"req_1","quotaLimits":{"status":"rejected","resetsAt":%d,"unifiedRateLimitFallbackAvailable":false,"rateLimitType":"five_hour","overageStatus":"rejected","overageDisabledReason":"org_level_disabled","upgradePaths":["upgrade_plan"],"isUsingOverage":false},"error":"rate_limit","isApiErrorMessage":true,"apiErrorStatus":429,"userType":"external","entrypoint":"cli","cwd":"/home/x/code/site","sessionId":"s1","version":"2.1.346","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"You've hit your 5-hour limit · resets 4:30am (America/New_York)"}]}}`, sidechain, resets)
}

// weeklyLine is the shape with the reset under apiErrorParams too (2026-11-27).
func weeklyLine(resets int64) string {
	return fmt.Sprintf(`{"isSidechain":false,"type":"assistant","timestamp":"2026-11-27T19:14:21.075Z","apiError":"usage_limit_reached","apiErrorParams":{"rate_limit_info":{"status":"rejected","resetsAt":%d,"rateLimitType":"seven_day_overage_included"}},"error":"rate_limit","isApiErrorMessage":true,"apiErrorStatus":429,"message":{"content":[{"type":"text","text":"You've hit your Fable limit · resets Nov 29 at 12am (America/New_York)."}]}}`, resets)
}

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s1.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLimitFromTranscript(t *testing.T) {
	now := time.Unix(1797000000, 0)
	reset := now.Unix() + 3600
	other := `{"type":"system","subtype":"turn_duration","timestamp":"2026-12-16T09:13:33.600Z"}`
	user := `{"type":"user","message":{"role":"user","content":"keep going on the rate_limit fix"}}`

	p := writeTranscript(t, user, capLine(reset, false), other)
	if lim, ok := LimitFromTranscript(p, now); !ok || lim.ResetsAt != reset || lim.Kind != "five_hour" {
		t.Fatalf("got %+v %v", lim, ok)
	}
	// A subagent's error is in the parent's file only as a sidechain line.
	if _, ok := LimitFromTranscript(writeTranscript(t, capLine(reset, true), other), now); ok {
		t.Fatal("read a sidechain error as the session's")
	}
	// The newest error wins; an older limit's reset, already past, is not this one's.
	if lim, _ := LimitFromTranscript(writeTranscript(t, capLine(reset-7200, false), user, capLine(reset, false)), now); lim.ResetsAt != reset {
		t.Fatalf("newest not taken: %+v", lim)
	}
	if _, ok := LimitFromTranscript(writeTranscript(t, capLine(now.Unix()-60, false), other), now); ok {
		t.Fatal("a reset already past was taken")
	}
	if lim, ok := LimitFromTranscript(writeTranscript(t, weeklyLine(reset)), now); !ok || lim.ResetsAt != reset || lim.Kind != "seven_day_overage_included" {
		t.Fatalf("weekly: %+v %v", lim, ok)
	}
	// A text that merely mentions rate_limit isn't an error line.
	if _, ok := LimitFromTranscript(writeTranscript(t, user), now); ok {
		t.Fatal("a user message was read as a limit")
	}
	if _, ok := LimitFromTranscript(filepath.Join(t.TempDir(), "missing.jsonl"), now); ok {
		t.Fatal("missing file")
	}
	// A FIFO (no writer) or a directory is refused at once, never waited on.
	fifo := filepath.Join(t.TempDir(), "fifo.jsonl")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() { _, ok := LimitFromTranscript(fifo, now); done <- ok }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("read a limit from a FIFO")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hung on a FIFO")
	}
	if _, ok := LimitFromTranscript(t.TempDir(), now); ok {
		t.Fatal("directory")
	}
	// Only the end of a long transcript is read, from a line boundary.
	pad := `{"type":"user","message":{"content":"` + strings.Repeat("x", 1000) + `"}}`
	lines := make([]string, 0, 400)
	for range 400 {
		lines = append(lines, pad)
	}
	if lim, ok := LimitFromTranscript(writeTranscript(t, append(lines, capLine(reset, false))...), now); !ok || lim.ResetsAt != reset {
		t.Fatalf("long transcript: %+v %v", lim, ok)
	}
}

func TestParseResets(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no tz database here")
	}
	at := time.Date(2026, 12, 16, 4, 13, 33, 0, ny)
	for _, c := range []struct {
		msg  string
		want time.Time
	}{
		{"You've hit your 5-hour limit · resets 4:30am (America/New_York)", time.Date(2026, 12, 16, 4, 30, 0, 0, ny)},
		{"You've hit your 5-hour limit · resets 3am (America/New_York)", time.Date(2026, 12, 17, 3, 0, 0, 0, ny)},
		{"You've hit your session limit · resets 11:30pm (America/New_York)", time.Date(2026, 12, 16, 23, 30, 0, 0, ny)},
		{"You've hit your 5-hour limit · resets 12pm (America/New_York)", time.Date(2026, 12, 16, 12, 0, 0, 0, ny)},
		{"You've hit your Fable limit · resets Dec 19 at 12am (America/New_York). Switch to another model", time.Date(2026, 12, 19, 0, 0, 0, 0, ny)},
		{"You've hit your weekly limit · resets Jan 2 at 9am (America/New_York)", time.Date(2027, 1, 2, 9, 0, 0, 0, ny)},
		// The form Claude Code 2.1.334 wrote on tealab ("resets Dec 6, 9am", 2026-12-03).
		{"You've hit your weekly limit · resets Dec 19, 9am (America/New_York)", time.Date(2026, 12, 19, 9, 0, 0, 0, ny)},
		// Another zone than the machine's.
		{"You've hit your 5-hour limit · resets 9:30am (UTC)", time.Date(2026, 12, 16, 9, 30, 0, 0, time.UTC)},
	} {
		if got := ParseResets(c.msg, at); got != c.want.Unix() {
			t.Errorf("%q: got %v, want %v", c.msg, time.Unix(got, 0).In(ny), c.want)
		}
	}
	for _, msg := range []string{"API Error: Connection to the API was lost", "resets 4:30am (Mars/Olympus)", "resets 13pm (UTC)", "resets Foo 3 at 1am (UTC)", ""} {
		if got := ParseResets(msg, at); got != 0 {
			t.Errorf("%q: got %d", msg, got)
		}
	}
}

func TestLimitName(t *testing.T) {
	for kind, want := range map[string]string{"five_hour": "5-hour", "seven_day": "weekly", "seven_day_opus": "weekly", "seven_day_overage_included": "weekly", "": "", "other": ""} {
		if got := LimitName(kind); got != want {
			t.Errorf("%q: %q", kind, got)
		}
	}
}

package usage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScanCountsSubagentsTowardParentAndIsIncremental(t *testing.T) {
	claude := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	t.Setenv("DOCKET_HOME", t.TempDir())
	proj := filepath.Join(claude, "projects", "-w-site")
	os.MkdirAll(filepath.Join(proj, "s1", "subagents"), 0o700)
	main := filepath.Join(proj, "s1.jsonl")
	// A day ago: a fixed date falls out of Scan's 30-day window in time.
	stamp := time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	line := func(sid string, in, out int) string {
		return `{"type":"assistant","sessionId":"` + sid + `","cwd":"/w/site","timestamp":"` + stamp + `","message":{"usage":{"input_tokens":` + itoa(in) + `,"output_tokens":` + itoa(out) + `,"cache_read_input_tokens":1000}}}` + "\n"
	}
	os.WriteFile(main, []byte(`{"type":"user","message":{"content":"hi"}}`+"\n"+line("s1", 10, 5)), 0o600)
	os.WriteFile(filepath.Join(proj, "s1", "subagents", "a1.jsonl"), []byte(line("agent-x", 3, 2)), 0o600)

	days, err := Scan(time.Now().Add(-30 * 24 * time.Hour))
	if err != nil || len(days) != 1 {
		t.Fatalf("days = %+v %v", days, err)
	}
	d := days[0]
	if d.SessionID != "s1" || d.Input != 13 || d.Output != 7 || d.CacheRead != 2000 || d.Cwd != "/w/site" {
		t.Fatalf("day = %+v", d)
	}
	f, _ := os.OpenFile(main, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(line("s1", 100, 50))
	f.Close()
	days, _ = Scan(time.Now().Add(-30 * 24 * time.Hour))
	if len(days) != 1 || days[0].Input != 113 || days[0].Output != 57 {
		t.Fatalf("incremental = %+v", days)
	}
}

func TestQuotaPrefersNewest(t *testing.T) {
	claude := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	t.Setenv("DOCKET_HOME", t.TempDir())
	os.WriteFile(filepath.Join(claude, "nightly_rate_limits.json"), []byte(`{"rate_limits":{"seven_day":{"used_percentage":40,"resets_at":5}},"captured_at":100}`), 0o600)
	q, ok := Read()
	if !ok || q.Windows["seven_day"].UsedPct != 40 {
		t.Fatalf("q = %+v", q)
	}
	Record([]byte(`{"rate_limits":{"five_hour":{"used_percentage":12,"resets_at":9}}}`))
	q, _ = Read()
	if q.Windows["five_hour"].UsedPct != 12 {
		t.Fatalf("q = %+v", q)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for i > 0 {
		s = string(rune('0'+i%10)) + s
		i /= 10
	}
	return s
}

// Claude Code writes a line per content block of a reply, each repeating the
// reply's usage: the reply counts once, even when its lines are read by two
// scans. Totals cached by an older docket are recounted.
func TestScanCountsEachReplyOnce(t *testing.T) {
	claude := t.TempDir()
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	t.Setenv("DOCKET_HOME", home)
	proj := filepath.Join(claude, "projects", "-w-site")
	os.MkdirAll(proj, 0o700)
	path := filepath.Join(proj, "s1.jsonl")
	stamp := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	block := func(msg, req, kind string) string {
		return `{"type":"assistant","sessionId":"s1","requestId":"` + req + `","timestamp":"` + stamp + `","message":{"id":"` + msg + `","content":[{"type":"` + kind + `"}],` +
			`"usage":{"input_tokens":2,"output_tokens":40,"cache_creation_input_tokens":300,"cache_read_input_tokens":5000}}}` + "\n"
	}
	result := `{"type":"user","message":{"content":[{"type":"tool_result","content":"ok"}]}}` + "\n"
	os.WriteFile(path, []byte(block("m1", "r1", "thinking")+block("m1", "r1", "text")+block("m1", "r1", "tool_use")), 0o600)
	since := time.Now().Add(-48 * time.Hour)
	days, _ := Scan(since)
	if len(days) != 1 || days[0].Output != 40 || days[0].CacheRead != 5000 || days[0].CacheWrite != 300 || days[0].Input != 2 {
		t.Fatalf("one reply in three lines = %+v", days)
	}
	// The reply's last tool call lands after a tool result, in the next
	// scan; then a second reply.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(result + block("m1", "r1", "tool_use") + block("m2", "r2", "text") + block("m2", "r2", "tool_use"))
	f.Close()
	days, _ = Scan(since)
	if len(days) != 1 || days[0].Output != 80 || days[0].CacheRead != 10000 {
		t.Fatalf("two replies = %+v", days)
	}
	// An older docket's cache, with every line counted, is read again.
	b, _ := os.ReadFile(filepath.Join(home, "usage-cache.json"))
	old := strings.Replace(string(b), `"version":2`, `"version":0`, 1)
	old = strings.Replace(old, `"output":80`, `"output":200`, 1)
	if old == string(b) {
		t.Fatalf("cache = %s", b)
	}
	os.WriteFile(filepath.Join(home, "usage-cache.json"), []byte(old), 0o600)
	days, _ = Scan(since)
	if len(days) != 1 || days[0].Output != 80 {
		t.Fatalf("after an old cache = %+v", days)
	}
}

// A forked session's file repeats the replies it was forked from (with the
// original or a new session id), and copies the original's subagents/. Each
// reply counts once in all. A reply whose first line was written before it
// finished counts its final output. A rewritten file counts its replies anew.
func TestScanCountsForkedAndGrowingRepliesOnce(t *testing.T) {
	claude, home := t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	t.Setenv("DOCKET_HOME", home)
	proj := filepath.Join(claude, "projects", "-w")
	for _, s := range []string{"s1", "s2", "s3"} {
		os.MkdirAll(filepath.Join(proj, s, "subagents"), 0o700)
	}
	stamp := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	line := func(sid, msg string, out int) string {
		return `{"type":"assistant","sessionId":"` + sid + `","requestId":"r-` + msg + `","timestamp":"` + stamp + `","message":{"id":"` + msg + `","usage":{"input_tokens":1,"output_tokens":` + itoa(out) + `,"cache_read_input_tokens":10}}}` + "\n"
	}
	write := func(rel, s string) { os.WriteFile(filepath.Join(proj, rel), []byte(s), 0o600) }
	since := time.Now().Add(-48 * time.Hour)
	out := func() map[string]int64 {
		days, _ := Scan(since)
		m := map[string]int64{}
		for _, d := range days {
			m[d.SessionID] += d.Output
		}
		return m
	}
	write("s1.jsonl", line("s1", "m1", 4)+line("s1", "m1", 40)) // first line written mid-reply
	write("s1/subagents/a.jsonl", line("agent-a", "m3", 100))
	if got := out(); got["s1"] != 140 {
		t.Fatalf("original = %v", got)
	}
	write("s2.jsonl", line("s1", "m1", 40)+line("s2", "m2", 7)) // fork keeping s1's id on copies
	write("s2/subagents/a.jsonl", line("agent-a", "m3", 100))   // its copy of subagents/
	write("s3.jsonl", line("s3", "m1", 40)+line("s3", "m4", 9)) // fork rewriting the id
	if got := out(); got["s1"] != 140 || got["s2"] != 7 || got["s3"] != 9 {
		t.Fatalf("after forks = %v", got)
	}
	write("s1.jsonl", line("s1", "m1", 40)) // rewritten, shorter
	if got := out(); got["s1"] != 140 || got["s2"] != 7 || got["s3"] != 9 {
		t.Fatalf("after a rewrite = %v", got)
	}
}

// The server's 8-day scans don't make a wider scan, or a fork made later,
// count a reply older than 8 days again.
func TestScanWindowsDontRecountOldReplies(t *testing.T) {
	claude, home := t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	t.Setenv("DOCKET_HOME", home)
	proj := filepath.Join(claude, "projects", "-w")
	os.MkdirAll(proj, 0o700)
	now := time.Now()
	line := func(sid, msg string, out int, at time.Time) string {
		return `{"type":"assistant","sessionId":"` + sid + `","timestamp":"` + at.UTC().Format(time.RFC3339) + `","message":{"id":"` + msg + `","usage":{"output_tokens":` + itoa(out) + `}}}` + "\n"
	}
	old, recent := now.Add(-10*24*time.Hour), now.Add(-time.Hour)
	week, month := now.Add(-8*24*time.Hour), now.Add(-30*24*time.Hour)
	out := func(since time.Time) map[string]int64 {
		days, _ := Scan(since)
		m := map[string]int64{}
		for _, d := range days {
			m[d.SessionID] += d.Output
		}
		return m
	}
	os.WriteFile(filepath.Join(proj, "s1.jsonl"), []byte(line("s1", "m1", 100, old)+line("s1", "m2", 5, recent)), 0o600)
	out(week)
	os.WriteFile(filepath.Join(proj, "s2.jsonl"), []byte(line("s1", "m1", 100, old)+line("s1", "m2", 5, recent)+line("s2", "m3", 7, now)), 0o600)
	out(week)
	if got := out(month); got["s1"] != 105 || got["s2"] != 7 {
		t.Fatalf("30 days after 8-day scans = %v", got)
	}
	if got := out(week); got["s1"] != 5 || got["s2"] != 7 {
		t.Fatalf("8 days = %v", got)
	}
	if got := out(month); got["s1"] != 105 || got["s2"] != 7 {
		t.Fatalf("30 days again = %v", got)
	}
}

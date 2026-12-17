package usage

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A usage limit stops a Claude Code session mid-work. Claude Code sometimes
// queues its own "the limit has reset, continue" prompt for when it resets,
// and sometimes doesn't; docket's server nudges a session that is still
// stopped a few minutes after the reset. These read when that is.

// Limit is the usage limit that stopped a session's turn.
type Limit struct {
	ResetsAt int64  // unix seconds; 0 if unknown
	Kind     string // Claude Code's rateLimitType: five_hour, seven_day, …
}

// tailBytes is how much of a transcript's end LimitFromTranscript reads: the
// error is its last message, followed by a few bookkeeping lines at most.
const tailBytes = 256 << 10

// LimitFromTranscript reads the usage limit from the newest usage-limit error
// at the end of a Claude Code transcript. Claude Code writes the error (with
// the limit's exact reset time) before it runs the StopFailure hook. A reset
// already past at `now` is an older limit's, not this one's: it's ignored.
func LimitFromTranscript(path string, now time.Time) (Limit, bool) {
	// Non-blocking, and only a regular file: the hook must never hang a
	// session on a FIFO or a device.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Limit{}, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return Limit{}, false
	}
	off := max(info.Size()-tailBytes, 0)
	buf := make([]byte, info.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
		return Limit{}, false
	}
	lines := bytes.Split(buf, []byte{'\n'})
	if off > 0 && len(lines) > 0 {
		lines = lines[1:] // starts mid-line
	}
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if !bytes.Contains(l, []byte(`"rate_limit"`)) {
			continue
		}
		var e struct {
			Type        string `json:"type"`
			Error       string `json:"error"`
			IsAPIError  bool   `json:"isApiErrorMessage"`
			IsSidechain bool   `json:"isSidechain"`
			Quota       *struct {
				ResetsAt int64  `json:"resetsAt"`
				Type     string `json:"rateLimitType"`
			} `json:"quotaLimits"`
			Params struct {
				Info *struct {
					ResetsAt int64  `json:"resetsAt"`
					Type     string `json:"rateLimitType"`
				} `json:"rate_limit_info"`
			} `json:"apiErrorParams"`
		}
		if json.Unmarshal(l, &e) != nil || e.Type != "assistant" || e.Error != "rate_limit" || !e.IsAPIError || e.IsSidechain {
			continue
		}
		var lim Limit
		if e.Quota != nil {
			lim = Limit{ResetsAt: e.Quota.ResetsAt, Kind: e.Quota.Type}
		}
		if lim.ResetsAt == 0 && e.Params.Info != nil {
			lim = Limit{ResetsAt: e.Params.Info.ResetsAt, Kind: e.Params.Info.Type}
		}
		if lim.ResetsAt <= now.Unix() {
			return Limit{}, false
		}
		return lim, true
	}
	return Limit{}, false
}

// resetsRe matches the reset in Claude Code's usage-limit message: "resets
// 4:30am (America/New_York)", "resets 3am (…)", "resets Nov 29 at 12am (…)",
// "resets Dec 6, 9am (…)".
var resetsRe = regexp.MustCompile(`resets (?:([A-Z][a-z]{2}) (\d{1,2})(?:,| at) )?(\d{1,2})(?::(\d{2}))?\s*([ap]m) \(([^)]+)\)`)

var months = map[string]time.Month{"Jan": 1, "Feb": 2, "Mar": 3, "Apr": 4, "May": 5, "Jun": 6, "Jul": 7, "Aug": 8, "Sep": 9, "Oct": 10, "Nov": 11, "Dec": 12}

// ParseResets reads the reset time from the text of Claude Code's usage-limit
// message, shown at `at`: the first such time after it. 0 if the message
// names none docket can read (the time zone unknown to this machine, say).
func ParseResets(msg string, at time.Time) int64 {
	m := resetsRe.FindStringSubmatch(msg)
	if m == nil {
		return 0
	}
	loc, err := time.LoadLocation(m[6])
	if err != nil {
		return 0
	}
	hour, _ := strconv.Atoi(m[3])
	minute, _ := strconv.Atoi(m[4])
	if hour < 1 || hour > 12 || minute > 59 {
		return 0
	}
	hour %= 12
	if m[5] == "pm" {
		hour += 12
	}
	local := at.In(loc)
	if m[1] != "" {
		mon, ok := months[m[1]]
		day, _ := strconv.Atoi(m[2])
		if !ok || day < 1 || day > 31 {
			return 0
		}
		t := time.Date(local.Year(), mon, day, hour, minute, 0, 0, loc)
		if t.Before(local.Add(-time.Hour)) {
			t = t.AddDate(1, 0, 0) // "Jan 2" read on Dec 30
		}
		return t.Unix()
	}
	t := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
	if !t.After(local) {
		t = t.AddDate(0, 0, 1)
	}
	return t.Unix()
}

// LimitName is how docket names a limit to people and agents.
func LimitName(kind string) string {
	switch {
	case strings.HasPrefix(kind, "five_hour"):
		return "5-hour"
	case strings.HasPrefix(kind, "seven_day"):
		return "weekly"
	}
	return ""
}

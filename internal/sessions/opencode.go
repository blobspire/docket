package sessions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// OpenCode keeps its sessions in one background service per user, which its
// TUI is a client of. docket reaches them through that service's API
// (`opencode api`): it lists them, and hands a session an answer or a
// message as a synthetic message, which the service gives the agent before
// its next model call (or wakes it with). OpenCode run on its own server
// (`--standalone`, as offload runs it) is out of docket's sight.

// OpenCodeBin is the OpenCode a person runs here (on PATH, or where its
// installer puts it), or "" where there is none.
func OpenCodeBin() string {
	if p, err := exec.LookPath("opencode"); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	p := filepath.Join(home, ".opencode", "bin", "opencode")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

// openCodeIDOK is an OpenCode session id.
var openCodeIDOK = regexp.MustCompile(`^ses_[A-Za-z0-9]{8,60}$`)

// IsOpenCode reports an OpenCode session id.
func IsOpenCode(id string) bool { return openCodeIDOK.MatchString(id) }

// openCode runs `opencode <args>` against the background service, if it is
// running: docket never starts it.
func openCode(stdin []byte, args ...string) ([]byte, error) {
	bin := OpenCodeBin()
	if bin == "" {
		return nil, errors.New("OpenCode isn't installed here")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	st, err := exec.CommandContext(ctx, bin, "service", "status").Output()
	// "stopped", or the running service's URL.
	if s := strings.TrimSpace(string(st)); err != nil || !strings.HasPrefix(s, "http") {
		return nil, errors.New("OpenCode's service isn't running")
	}
	c := exec.CommandContext(ctx, bin, args...)
	if stdin != nil {
		c.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return nil, fmt.Errorf("opencode %s: %v %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// openCodeRecent is how long since its last activity an idle OpenCode
// session still counts as running: the service keeps every session ever.
const openCodeRecent = 12 * time.Hour

// listOpenCode returns OpenCode's recent top-level sessions.
func listOpenCode() []Live {
	if OpenCodeBin() == "" {
		return nil
	}
	// Root sessions only, unarchived: a burst of subagent sessions can't
	// push a person's out of the newest 100.
	b, err := openCode(nil, "api", "session.list", "--param", "limit=100", "--param", "order=desc", "--param", "parentID=null", "--param", "archived=false")
	if err != nil {
		return nil
	}
	var list struct {
		Data []struct {
			ID       string `json:"id"`
			ParentID string `json:"parentID"`
			Title    string `json:"title"`
			Time     struct {
				Updated  float64 `json:"updated"`
				Archived float64 `json:"archived"`
			} `json:"time"`
			Location struct {
				Directory string `json:"directory"`
			} `json:"location"`
		} `json:"data"`
	}
	if json.Unmarshal(b, &list) != nil {
		return nil
	}
	active := map[string]bool{}
	if b, err := openCode(nil, "api", "session.active"); err == nil {
		var a struct {
			Data map[string]json.RawMessage `json:"data"`
		}
		if json.Unmarshal(b, &a) == nil {
			for id := range a.Data {
				active[id] = true
			}
		}
	}
	var out []Live
	for _, s := range list.Data {
		updated := int64(s.Time.Updated)
		if !IsOpenCode(s.ID) || s.ParentID != "" || s.Time.Archived > 0 {
			continue // a subagent's session is its parent's business
		}
		if !active[s.ID] && time.Since(time.UnixMilli(updated)) > openCodeRecent {
			continue
		}
		status := "idle"
		if active[s.ID] {
			status = "busy"
		}
		out = append(out, Live{Agent: "opencode", ID: s.ID, Cwd: s.Location.Directory, Kind: "interactive",
			Status: status, Name: s.Title, Updated: updated})
	}
	return out
}

// SendOpenCode hands text to an OpenCode session as a synthetic message:
// before its next model call if it is working, starting it if wake (else at
// its next run). key makes a resend the same message, never a second one.
func SendOpenCode(id, key, text string, wake bool) error {
	if !IsOpenCode(id) {
		return fmt.Errorf("bad OpenCode session id %q", id)
	}
	body, _ := json.Marshal(map[string]any{
		"id": "msg_docket" + strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
				return r
			}
			return -1
		}, key),
		"text":        text,
		"description": "docket",
		"delivery":    "steer",
		"resume":      wake,
	})
	_, err := openCode(nil, "api", "session.synthetic", "--param", "sessionID="+id, "--data", string(body))
	if err != nil && (strings.Contains(err.Error(), "NotFoundError") || strings.Contains(err.Error(), "HTTP 404")) {
		return ErrGone
	}
	return err
}

// ErrGone: OpenCode has no such session (it was deleted).
var ErrGone = errors.New("OpenCode has no such session")

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/store"
	"github.com/blobspire/docket/internal/ulid"
)

// loginKey is the alert that the Claude login docket uses is about to expire.
const loginKey = "claude-login"

const (
	loginCheckEvery = time.Hour
	loginWarnBefore = 3 * 24 * time.Hour
)

// serverName is what the machine docket runs on is called.
func (s *Server) serverName() string {
	if m, ok := s.localMachine(); ok {
		return m.Name
	}
	return "the docket server"
}

// openKey is the item on the docket (or snoozed) with a dedupe key, or "".
func (s *Server) openKey(key string) string {
	items, _ := s.st.Items("open", "snoozed")
	for _, it := range items {
		if it.DedupeKey == key {
			return it.ID
		}
	}
	return ""
}

// watchLogin warns a few days before the Claude login docket sorts mail with
// expires (it can't be renewed past that, only signed in to again), and
// closes the warning after a new sign-in. It asks claude once an hour, which
// runs no model. A claude that doesn't say when its login expires changes
// nothing.
func (s *Server) watchLogin(ctx context.Context, now time.Time) {
	if at, err := parseUnix(s.st.Get("login:checked_at")); err == nil && now.Sub(time.Unix(at, 0)) < loginCheckEvery {
		return
	}
	s.st.Set("login:checked_at", strconv.FormatInt(now.Unix(), 10))
	exp, known := s.loginExpiry(ctx)
	switch {
	case s.loginItemCovers():
		return // whatever the date says, Claude is signed out, and that item says what to do
	case !known:
		return
	case exp.IsZero() || exp.Sub(now) > loginWarnBefore:
		s.resolveKey(loginKey, "Claude's login is good again")
		return
	}
	exp = exp.In(s.cfg.loc)
	where, what := s.serverName(), "expires "+exp.Format("Mon Jan 2 at 15:04")
	if !exp.After(now) {
		what = "expired " + exp.Format("Mon Jan 2 at 15:04")
	}
	s.watch(store.Item{ID: ulid.ItemID(), Ongoing: true, Kind: "health", Source: ingest.SrcWatchdog, Machine: where, DedupeKey: loginKey,
		Project: s.cfg.SystemProject, Urgency: "soon",
		Title: fmt.Sprintf("Claude login on %s %s", where, what),
		Body: fmt.Sprintf("After that, docket can't sort email, draft replies or route ideas, and sessions on %s can't start. To renew it, run `claude auth login` on %s. This closes itself within an hour of signing in.",
			where, where)})
}

// loginExpiry asks claude when its login expires: zero if it never does.
// known is false when claude is signed out (a check that fails reports
// that) or didn't say.
func (s *Server) loginExpiry(ctx context.Context) (exp time.Time, known bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.chiefDefaults().Claude, "auth", "status")
	cmd.WaitDelay = time.Second // Check now waits for this: never for a child that keeps its output open
	cmd.Env = append(os.Environ(), "DOCKET_INTERNAL=1")
	out, _ := cmd.Output() // exits 1 when signed out, and still says so
	var st struct {
		LoggedIn bool            `json:"loggedIn"`
		Expires  json.RawMessage `json:"loginExpiresAt"` // absent on an older claude
	}
	if json.Unmarshal(out, &st) != nil || !st.LoggedIn || len(st.Expires) == 0 {
		return time.Time{}, false
	}
	if string(st.Expires) == "null" {
		return time.Time{}, true
	}
	var at string
	if json.Unmarshal(st.Expires, &at) != nil {
		return time.Time{}, false
	}
	exp, err := time.Parse(time.RFC3339, at)
	return exp, err == nil
}

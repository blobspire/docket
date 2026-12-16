package hook

import (
	"errors"
	"os"
	"time"

	"github.com/blobspire/docket/internal/mailbox"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/spool"
)

// WakeAfter is how long an answer may wait in the mailbox for an idle session
// before it's typed into the session's tmux pane instead. A session's waiter
// takes an answer within a second, so one still waiting this long means no
// waiter is armed: it gave up after defaultWaitMax, or Claude Code restarted
// its hooks. The server does the same for the machines it reaches over SSH.
const WakeAfter = 3 * time.Minute

// Paster types text into a tmux pane when that's safe (sessions.SendTmux).
type Paster struct {
	Check func(pane string) error
	Send  func(pane, text string) error
}

// WakeIdle types answers that waited too long into their idle sessions' tmux
// panes, on a machine the server can't reach (a laptop's `docket sync`). It
// returns how many sessions it woke.
func WakeIdle(live []sessions.Live, box mailbox.Box, sp spool.Spool, p Paster, getenv func(string) string) int {
	if p.Check == nil {
		p.Check = sessions.CheckTmux
	}
	if p.Send == nil {
		p.Send = sessions.SendTmux
	}
	woke := 0
	for _, l := range live {
		pane := sessions.PaneOf(l.Tmux)
		if l.Status != "idle" || pane == "" || box.LoudWaiting(l.ID) < WakeAfter {
			continue
		}
		if p.Check(pane) != nil {
			continue // someone is attached, or typing: try again next sync
		}
		ds, err := box.Claim(l.ID) // quiet ones ride along, as with the waiter
		if err != nil || len(ds) == 0 {
			continue // a hook took them meanwhile
		}
		if err := p.Send(pane, mailbox.Text(ds)); err != nil {
			box.Unclaim(l.ID, ds)
			continue
		}
		receipts(ds, sp, getenv, "tmux")
		woke++
	}
	return woke
}

// OpenCodeSender hands text to an OpenCode session (sessions.SendOpenCode).
type OpenCodeSender func(id, key, text string, wake bool) error

// DeliverOpenCode hands waiting answers and messages to OpenCode sessions
// through OpenCode's service: no hook of theirs takes them from the mailbox.
// Loud ones wake an idle session; quiet ones wait for its next run. only
// limits it to one session ("" for all). It stops at the first failure of
// the service (down or slow: the rest wait for the next try), and drops what
// was for a session OpenCode no longer has. It returns how many sessions it
// reached.
func DeliverOpenCode(box mailbox.Box, sp spool.Spool, send OpenCodeSender, only string) int {
	if send == nil {
		send = sessions.SendOpenCode
	}
	reached := 0
	for _, sid := range box.Sessions() {
		if (only != "" && sid != only) || !sessions.IsOpenCode(sid) || !box.Pending(sid) {
			continue
		}
		ds, err := box.Claim(sid)
		if err != nil || len(ds) == 0 {
			continue
		}
		var sent []mailbox.Delivery
		down := false
		for i, d := range ds {
			err := send(sid, d.ID, mailbox.Text([]mailbox.Delivery{d}), !d.Quiet)
			if errors.Is(err, sessions.ErrGone) {
				break // left claimed, for the mailbox's GC: nobody to give them to
			}
			if err != nil {
				box.Unclaim(sid, ds[i:]) // next time
				down = true
				break
			}
			sent = append(sent, d)
		}
		if len(sent) > 0 {
			// Written for the session, not for whoever ran this (its tmux
			// pane, lead or idea aren't the session's).
			receipts(sent, sp, openCodeEnv, "opencode")
			reached++
		}
		if down {
			break
		}
	}
	return reached
}

// openCodeEnv is the environment OpenCode's receipts are written with.
func openCodeEnv(k string) string {
	switch k {
	case "DOCKET_AGENT":
		return "opencode"
	case "USER", "HOME", "DOCKET_HOME", "DOCKET_MACHINE":
		return os.Getenv(k)
	}
	return ""
}

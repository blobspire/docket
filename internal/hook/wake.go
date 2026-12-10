package hook

import (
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

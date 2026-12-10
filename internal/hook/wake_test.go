package hook

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/config"
	"github.com/blobspire/docket/internal/mailbox"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/spool"
)

// age makes a session's waiting deliveries look older than they are.
func age(t *testing.T, sid string, d time.Duration) {
	t.Helper()
	dir := filepath.Join(config.MailboxDir(), "inbox", sid)
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		old := time.Now().Add(-d)
		os.Chtimes(filepath.Join(dir, e.Name()), old, old)
	}
}

// An answer that reaches a laptop after the session's waiter gave up (an idea
// session left idle overnight) is typed into the session's tmux pane, once.
func TestWakeIdleTypesALateAnswerIntoThePane(t *testing.T) {
	getenv := setup(t)
	box := mailbox.Box{Dir: config.MailboxDir()}
	sp := spool.Spool{Dir: config.SpoolDir()}
	put(t, "s1", "[docket dk-12345678 #nonce1] Cole's answer: Chose: Build it.")
	live := []sessions.Live{{ID: "s1", Status: "idle", Tmux: "idea-aaaaaaaa-1:@1.%7"}}
	var typed []string
	p := Paster{Check: func(string) error { return nil }, Send: func(pane, text string) error {
		typed = append(typed, pane+" "+text)
		return nil
	}}

	// Just arrived: a waiter, if there is one, takes it.
	if n := WakeIdle(live, box, sp, p, getenv); n != 0 || len(typed) != 0 {
		t.Fatalf("typed a fresh answer: %v", typed)
	}
	age(t, "s1", WakeAfter+time.Second)
	if n := WakeIdle(live, box, sp, p, getenv); n != 1 || len(typed) != 1 || !strings.HasPrefix(typed[0], "%7 ") || !strings.Contains(typed[0], "Chose: Build it.") {
		t.Fatalf("typed = %v", typed)
	}
	if box.Pending("s1") || receiptCount(t) != 1 {
		t.Fatalf("pending %v, receipts %d", box.Pending("s1"), receiptCount(t))
	}
	if n := WakeIdle(live, box, sp, p, getenv); n != 0 || len(typed) != 1 {
		t.Fatal("typed twice")
	}
}

func TestWakeIdleLeavesWhatItShouldnt(t *testing.T) {
	getenv := setup(t)
	box := mailbox.Box{Dir: config.MailboxDir()}
	sp := spool.Spool{Dir: config.SpoolDir()}
	ok := func(string) error { return nil }
	var typed int
	send := func(string, string) error { typed++; return nil }

	put(t, "busy", "[docket dk-12345678 #nonce1] an answer")
	put(t, "notmux", "[docket dk-12345678 #nonce1] an answer")
	put(t, "attached", "[docket dk-12345678 #nonce1] an answer")
	box.Put(mailbox.Delivery{ID: "01Dquiet", SessionID: "quiet", Nonce: "n2", Text: "a note", Quiet: true})
	for _, s := range []string{"busy", "notmux", "attached", "quiet"} {
		age(t, s, time.Hour)
	}
	live := []sessions.Live{
		{ID: "busy", Status: "busy", Tmux: "a:@1.%1"},  // its hooks hand it over at the next tool call
		{ID: "notmux", Status: "idle"},                 // nowhere to type
		{ID: "quiet", Status: "idle", Tmux: "c:@1.%3"}, // quiet ones never wake a session
	}
	WakeIdle(live, box, sp, Paster{Check: ok, Send: send}, getenv)
	// Someone is attached (or typing): left for the next sync.
	WakeIdle([]sessions.Live{{ID: "attached", Status: "idle", Tmux: "b:@1.%2"}}, box, sp,
		Paster{Check: func(string) error { return sessions.ErrUnsafe }, Send: send}, getenv)
	if typed != 0 {
		t.Fatalf("typed %d", typed)
	}
	for _, s := range []string{"busy", "notmux", "attached", "quiet"} {
		if !box.Pending(s) {
			t.Fatalf("%s's delivery was taken", s)
		}
	}

	// Typing failed after it was taken: put back, for the next sync.
	WakeIdle([]sessions.Live{{ID: "attached", Status: "idle", Tmux: "b:@1.%2"}}, box, sp,
		Paster{Check: ok, Send: func(string, string) error { return errors.New("tmux: no server") }}, getenv)
	if !box.Pending("attached") || !box.PendingLoud("attached") || receiptCount(t) != 0 {
		t.Fatal("a failed paste lost the answer")
	}
	if n := WakeIdle([]sessions.Live{{ID: "attached", Status: "idle", Tmux: "b:@1.%2"}}, box, sp, Paster{Check: ok, Send: send}, getenv); n != 1 || typed != 1 {
		t.Fatalf("the next sync should type it: %d", n)
	}
}

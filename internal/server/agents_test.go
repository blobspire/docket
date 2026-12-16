package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/hook"
	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/mailbox"
	"github.com/blobspire/docket/internal/spool"
	"github.com/blobspire/docket/internal/store"
)

// A shared machine guesses the time-derived start of an
// OpenCode (ses_…) or Codex (UUIDv7) session id on a personal machine.
func TestSharedCantGuessTimeOrderedIDs(t *testing.T) {
	e := newEnv(t, peersConfig)
	e.s.st.EnsureProject("robots", "")
	e.s.st.SetDir("lab", "/home/c/robots", "robots")
	add := func(id, machine, name, cwd string) {
		e.s.st.PatchSession(id, store.SessionPatch{Machine: store.Str(machine), Name: store.Str(name), Cwd: store.Str(cwd),
			HasPlugin: store.Bool(true), State: store.Str("idle"), Kind: store.Str("interactive")})
	}
	add("lab-sess-1", "lab", "prep-real", "/home/c/robots")
	// Two OpenCode sessions on the laptop started within the same ~17 minutes,
	// and a Codex session: none in the lab's projects, refs never given to it.
	add("ses_d82e241eeffeldxmfuqkIL7eN2", "laptop", "Health Master", "/Users/c/health")
	add("ses_d82e241b3ffevRm2hvNBIlGUQR", "laptop", "tax return 2026", "/Users/c/taxes")
	add("019b2a7e-1c3d-7a11-9f00-3c1d2e4f5a6b", "laptop", "codex private", "/Users/c/private")
	n := 0
	send := func(to string) {
		n++
		payload, _ := json.Marshal(map[string]string{"to": to, "text": "probe"})
		id := fmt.Sprintf("01LABPROBE%02d", n)
		e.s.st.IngestBatch("lab", []store.RawEvent{{ID: id, Event: "cli.send", SessionID: "lab-sess-1",
			Body: []byte(`{"id":"` + id + `","v":1,"event":"cli.send","session_id":"lab-sess-1","machine":"lab","payload":` + string(payload) + `}`)}}, fmt.Sprintf("c%d", n))
		if _, err := ingest.ProcessWith(e.s.st, 100, e.s.ingestOptions()); err != nil {
			t.Fatal(err)
		}
	}
	send("ses_d82e")     // 8 chars: the 17-minute bucket both laptop sessions share
	send("ses_d82e241e") // a narrower time prefix: one session
	send("019b2a7e")     // a 65-second bucket of Codex start times
	send("laptop:ses_d82e241b")
	pending, _ := e.s.st.DueDeliveries()
	for _, d := range pending {
		switch {
		case d.Kind == messageKind:
			t.Logf("DELIVERED to %s (%s)", d.SessionID, d.Question)
		case d.SessionID == "lab-sess-1":
			t.Logf("NOTE to lab: %s", d.Text)
		}
	}
	for _, d := range pending {
		if d.SessionID == "lab-sess-1" && (strings.Contains(d.Text, "Health Master") || strings.Contains(d.Text, "tax return")) {
			t.Errorf("a refusal told the shared machine the names of sessions it can't see: %s", d.Text)
		}
		if d.Kind == messageKind && d.SessionID != "lab-sess-1" {
			t.Errorf("the shared machine reached %s by a guessed time prefix %q", d.SessionID, d.Question)
		}
	}
}

// Review probe: [resume] ended = false, and the answer's session is an
// ended OpenCode session (dropped from the list: idle 12 h, archived, ...).
// An ended OpenCode session is never started for an answer, whatever
// [resume] says: it would run under OpenCode's own permissions.
func TestEndedOpenCodeSessionIsNeverWoken(t *testing.T) {
	for _, cfg := range []string{"[resume]\nended = false\n", ""} {
		t.Run(fmt.Sprintf("resume=%v", cfg == ""), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("PATH", "/usr/bin:/bin") // no opencode here: the delivery stays in the mailbox
			e := newEnv(t, cfg+"[[machine]]\nname = \"box\"\nmode = \"local\"\n")
			sid := "ses_d82e241eeffeldxmfuqkIL7eN2"
			e.s.st.PatchSession(sid, store.SessionPatch{Machine: store.Str("box"), State: store.Str("ended"), HasPlugin: store.Bool(true),
				Cwd: store.Str(t.TempDir()), Agent: store.Str("opencode"), Kind: store.Str("interactive")})
			e.s.st.UpsertItem(store.Item{ID: "dk-resoff02", Kind: "ask", Title: "Ship?", Project: "w", Options: []string{"yes", "no"}, Source: "cli", SessionID: sid, Machine: "box"})
			if err := e.s.Decide("dk-resoff02", Action{Kind: "choose", Option: 0}); err != nil {
				t.Fatal(err)
			}
			e.s.deliverAll(context.Background())
			files, _ := filepath.Glob(filepath.Join(os.Getenv("DOCKET_HOME"), "mailbox", "inbox", sid, "*"))
			t.Logf("waiting for the OpenCode session: %v", files)
			box := mailbox.Box{Dir: filepath.Join(os.Getenv("DOCKET_HOME"), "mailbox")}
			var woke []bool
			hook.DeliverOpenCode(box, spool.Spool{Dir: t.TempDir()}, func(id, key, text string, wake bool) error {
				woke = append(woke, wake)
				return nil
			}, "")
			t.Logf("handed to OpenCode with resume=%v", woke)
			for _, w := range woke {
				if w {
					t.Error("with resuming off, an answer to an ended OpenCode session starts it running (resume:true) as soon as it is handed over")
				}
			}
			if len(woke) == 0 {
				t.Error("the answer never reached the mailbox")
			}
		})
	}
}

// The same on a laptop, where docket sync hands deliveries out.
func TestEndedOpenCodeSessionIsNeverWokenFromALaptop(t *testing.T) {
	for _, cfg := range []string{"[resume]\nended = false\n", ""} {
		e := newEnv(t, cfg+pushCfg)
		sid := "ses_d82e241eeffeldxmfuqkIL7eN2"
		e.s.st.PatchSession(sid, store.SessionPatch{Machine: store.Str("laptop"), State: store.Str("ended"), HasPlugin: store.Bool(true),
			Cwd: store.Str(t.TempDir()), Agent: store.Str("opencode"), Kind: store.Str("interactive")})
		e.s.st.UpsertItem(store.Item{ID: "dk-push0001", Kind: "ask", Title: "Ship?", Project: "w", Options: []string{"yes", "no"}, Source: "cli", SessionID: sid, Machine: "laptop"})
		if err := e.s.Decide("dk-push0001", Action{Kind: "choose", Option: 0}); err != nil {
			t.Fatal(err)
		}
		e.s.deliverAll(context.Background())
		reply := syncLaptop(t, e)
		for _, d := range reply.Deliveries {
			t.Logf("cfg=%q handed out to %s quiet=%v", cfg, d.SessionID, d.Quiet)
			if d.SessionID == sid && !d.Quiet {
				t.Errorf("cfg=%q: an ended OpenCode session's answer goes to the laptop loud: its sync wakes (resume:true) the session", cfg)
			}
		}
	}
}

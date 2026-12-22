package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/mailbox"
	"github.com/blobspire/docket/internal/pushack"
	"github.com/blobspire/docket/internal/server"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/spool"
	"github.com/blobspire/docket/internal/store"
)

// fakeSSH puts an ssh first on PATH that runs this binary as the server's
// docket. While the file lose exists, it runs the command and loses its
// reply (once), as a dropped connection would.
func fakeSSH(t *testing.T, cfgPath string) (lose string) {
	t.Helper()
	bin := t.TempDir()
	self, _ := os.Executable()
	lose = filepath.Join(bin, "lose-next-reply")
	script := `#!/bin/sh
while [ "$1" = "-o" ]; do shift 2; done
shift # the host
cmd=$(printf '%s' "$1" | sed 's|^~/.local/bin/docket ||')
export DOCKET_TEST_AS_DOCKET=1 DOCKET_CONFIG='` + cfgPath + `'
if [ -e '` + lose + `' ]; then
	rm -f '` + lose + `'
	eval "'` + self + `' $cmd" >/dev/null
	exit 255
fi
eval "'` + self + `' $cmd"
`
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return lose
}

// A sync reply lost on its way: the answer it carried arrives with the next
// sync, and once the laptop has acknowledged it, the server stops handing
// it out.
func TestSyncAfterALostReply(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DOCKET_HOME", filepath.Join(home, ".docket"))
	os.MkdirAll(filepath.Join(home, ".docket"), 0o700)
	os.WriteFile(filepath.Join(home, ".docket", "machine"), []byte("laptop\n"), 0o600)
	cfgPath := filepath.Join(home, "server.toml")
	os.WriteFile(cfgPath, []byte(`data_dir = "`+filepath.Join(home, "data")+`"
person = "Cole"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "laptop"
mode = "push"
`), 0o600)
	srv := func() *server.Server {
		cfg, err := server.LoadConfig(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		s, err := server.Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := srv()
	st := s.Store()
	st.PatchSession("s-lap", store.SessionPatch{Machine: store.Str("laptop"), State: store.Str("idle"), HasPlugin: store.Bool(true)})
	if err := st.AddDelivery(store.Delivery{ID: "01DELIVERY0000000000000001", ItemID: "dk-lap00001", Machine: "laptop", SessionID: "s-lap", Nonce: "nonce001", Text: "Cole's answer: yes", Kind: "answer"}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	lose := fakeSSH(t, cfgPath)
	box := mailbox.Box{Dir: filepath.Join(home, ".docket", "mailbox")}
	sync := func() int { return run([]string{"sync", "--server", "srv", "--quiet"}, nil, os.Stdout, os.Stderr) }

	os.WriteFile(lose, nil, 0o600)
	if code := sync(); code == 0 {
		t.Fatal("the sync whose reply was lost succeeded")
	}
	if box.Pending("s-lap") {
		t.Fatal("the lost reply's answer reached the mailbox")
	}
	time.Sleep(1100 * time.Millisecond) // a later second than the hand-out
	if code := sync(); code != 0 {
		t.Fatalf("sync exited %d", code)
	}
	if !box.Pending("s-lap") {
		t.Fatal("the answer from the lost reply never came")
	}
	if d, _ := pushack.Load().Pending(); len(d) != 1 {
		t.Fatalf("acknowledgements to send: %v", d)
	}
	time.Sleep(1100 * time.Millisecond)
	if code := sync(); code != 0 {
		t.Fatalf("sync exited %d", code)
	}
	if d, _ := pushack.Load().Pending(); len(d) != 0 {
		t.Fatalf("acknowledgements the server recorded are still kept: %v", d)
	}
	s = srv()
	var status string
	var attempts, due int
	s.Store().DB.QueryRow(`SELECT status, attempts, ack_due FROM deliveries WHERE id='01DELIVERY0000000000000001'`).Scan(&status, &attempts, &due)
	if status != "sent" || attempts != 2 || due != 0 {
		t.Fatalf("on the server: %s, %d attempts, ack due %d", status, attempts, due)
	}

	// Handed out once more long after (its item closed and reopened, say),
	// when the mailbox has forgotten its claimed copy: it lands no second
	// time (review round 3), and is acknowledged again.
	box.Claim("s-lap")
	os.RemoveAll(filepath.Join(home, ".docket", "mailbox", "claimed"))
	s.Store().DB.Exec(`UPDATE deliveries SET status='pending' WHERE id='01DELIVERY0000000000000001'`)
	s.Close()
	time.Sleep(1100 * time.Millisecond)
	if code := sync(); code != 0 {
		t.Fatalf("sync exited %d", code)
	}
	if box.Pending("s-lap") {
		t.Fatal("a delivery the laptop had already got landed again")
	}
	if d, _ := pushack.Load().Pending(); len(d) != 1 {
		t.Fatalf("not acknowledged again: %v", d)
	}
}

// The tests never reach the machine's real tmux, which Tmux() would find
// at an absolute path even with tmux off PATH (review round 1).
func TestTestsNeverRunTheRealTmux(t *testing.T) {
	if p := sessions.Tmux(); !strings.HasPrefix(p, "/nonexistent/") {
		t.Fatalf("Tmux() = %s", p)
	}
}

// The 50th page of a sync says it's the last (review round 2 of PR #43):
// the server hands out what's waiting on a sync's last page.
func TestLastPageRewritesTheTrailer(t *testing.T) {
	exp := []byte(`{"id":"a"}` + "\n" + `{"_cursor":"seg:1","_more":true}` + "\n")
	out := lastPage(exp, spool.Trailer{Cursor: "seg:1"})
	want := `{"id":"a"}` + "\n" + `{"_cursor":"seg:1","_more":false}` + "\n"
	if out.String() != want {
		t.Fatalf("got %q", out.String())
	}
}

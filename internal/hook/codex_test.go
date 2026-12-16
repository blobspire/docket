package hook

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/config"
	"github.com/blobspire/docket/internal/mailbox"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/spool"
)

func TestCodexStopDeliversByBlocking(t *testing.T) {
	t.Setenv("DOCKET_HOME", t.TempDir())
	box := mailbox.Box{Dir: config.MailboxDir()}
	box.Put(mailbox.Delivery{ID: "d1", SessionID: "019b-codex-thread", Nonce: "n1", Text: "[docket #n1] hello"})
	getenv := func(k string) string { return "" }
	var out bytes.Buffer
	if _, err := Run("Stop", "codex", strings.NewReader(`{"session_id":"019b-codex-thread","stop_hook_active":false}`), &out, &bytes.Buffer{}, getenv); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got["decision"] != "block" || !strings.Contains(got["reason"], "hello") {
		t.Fatalf("stop output %q", out.String())
	}
	if box.Pending("019b-codex-thread") {
		t.Fatal("still waiting")
	}
	// The records say Codex.
	for _, r := range spoolRecords(t, spool.Spool{Dir: config.SpoolDir()}) {
		if r.Agent != "codex" {
			t.Fatalf("record %s from agent %q", r.Event, r.Agent)
		}
	}
	// A stop the hook already blocked once isn't blocked again.
	box.Put(mailbox.Delivery{ID: "d2", SessionID: "019b-codex-thread", Nonce: "n2", Text: "again"})
	out.Reset()
	Run("Stop", "codex", strings.NewReader(`{"session_id":"019b-codex-thread","stop_hook_active":true}`), &out, &bytes.Buffer{}, getenv)
	if out.Len() != 0 || !box.Pending("019b-codex-thread") {
		t.Fatalf("blocked a continued stop: %q", out.String())
	}
}

func TestDeliverOpenCode(t *testing.T) {
	t.Setenv("DOCKET_HOME", t.TempDir())
	box := mailbox.Box{Dir: config.MailboxDir()}
	sp := spool.Spool{Dir: config.SpoolDir()}
	box.Put(mailbox.Delivery{ID: "d1", SessionID: "ses_abcdefgh12345678", Nonce: "n1", Text: "loud"})
	box.Put(mailbox.Delivery{ID: "d2", SessionID: "ses_abcdefgh12345678", Nonce: "n2", Text: "quiet", Quiet: true})
	box.Put(mailbox.Delivery{ID: "d3", SessionID: "claude-session-1234", Nonce: "n3", Text: "not OpenCode's"})
	type call struct {
		id, key string
		wake    bool
	}
	var calls []call
	n := DeliverOpenCode(box, sp, func(id, key, text string, wake bool) error {
		calls = append(calls, call{id, key, wake})
		return nil
	}, func(string) string { return "" })
	if n != 1 || len(calls) != 2 || box.Pending("ses_abcdefgh12345678") || !box.Pending("claude-session-1234") {
		t.Fatalf("reached %d, calls %+v", n, calls)
	}
	for _, c := range calls {
		if c.wake != (c.key == "d1") {
			t.Fatalf("call %+v: only the loud one wakes the session", c)
		}
	}
	recs := spoolRecords(t, sp)
	if len(recs) != 2 || recs[0].Agent != "opencode" {
		t.Fatalf("receipts %+v", recs)
	}
	// The service is down: the deliveries wait.
	box.Put(mailbox.Delivery{ID: "d4", SessionID: "ses_abcdefgh12345678", Nonce: "n4", Text: "later"})
	DeliverOpenCode(box, sp, func(id, key, text string, wake bool) error { return errSent }, func(string) string { return "" })
	if !box.Pending("ses_abcdefgh12345678") {
		t.Fatal("lost a delivery the service didn't take")
	}
}

func spoolRecords(t *testing.T, sp spool.Spool) []record.Record {
	t.Helper()
	lines, err := sp.Tail(1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []record.Record
	for _, l := range lines {
		var r record.Record
		if json.Unmarshal(l, &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

var errSent = errFake("service down")

type errFake string

func (e errFake) Error() string { return string(e) }

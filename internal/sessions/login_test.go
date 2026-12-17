package sessions

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fakeAuth(t *testing.T, out string) (home, bin string) {
	t.Helper()
	home = t.TempDir()
	bin = filepath.Join(home, ".local", "bin", "claude")
	os.MkdirAll(filepath.Dir(bin), 0o755)
	os.WriteFile(filepath.Join(home, "out"), []byte(out), 0o644)
	os.WriteFile(bin, []byte("#!/bin/sh\n[ \"$1 $2\" = \"auth status\" ] || exit 9\ncat '"+home+"/out'\nexit 1\n"), 0o755)
	return home, bin
}

func TestCheckLogin(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		out        string
		err        bool
		out_       bool // signed out
		known      bool
		expiresSet bool
	}{
		{`{"loggedIn":true,"loginExpiresAt":"2026-12-26T21:04:05.702Z"}`, false, false, true, true},
		{`{"loggedIn":true,"loginExpiresAt":"2026-11-29T11:59:00.000Z"}`, false, true, true, true},
		{`{"loggedIn":true,"loginExpiresAt":null}`, false, false, true, false},
		{`{"loggedIn":true}`, false, false, false, false},
		{`{"loggedIn":true,"loginExpiresAt":"later"}`, false, false, false, false},
		{`{"loggedIn":false,"loginExpiresAt":null}`, false, true, true, false},
		{`{"something":1}`, true, false, false, false},
		{`not json`, true, false, false, false},
		{``, true, false, false, false},
	} {
		_, bin := fakeAuth(t, c.out)
		l, err := CheckLogin(context.Background(), bin)
		if (err != nil) != c.err {
			t.Errorf("%s: err %v", c.out, err)
			continue
		}
		if err == nil && (l.Out(now) != c.out_ || l.Known != c.known || !l.Expires.IsZero() != c.expiresSet) {
			t.Errorf("%s: %+v (out %v)", c.out, l, l.Out(now))
		}
	}
	if _, err := CheckLogin(context.Background(), "/nonexistent/claude"); err == nil {
		t.Error("a missing claude can't tell")
	}
}

// A session someone is waiting on never starts where claude is signed out.
func TestAHelperIsntStartedWhereClaudeIsSignedOut(t *testing.T) {
	home, bin := fakeAuth(t, `{"loggedIn":false}`)
	t.Setenv("PATH", filepath.Dir(bin)+":/usr/bin:/bin")
	err := Start(StartOpts{Name: "help-abcdefgh-1", Idea: "help-abcdefgh", Cwd: home, Home: home, Prompt: "hi"})
	if err == nil || !IsSignedOut(err.Error()) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".docket", "run")); err == nil {
		t.Fatal("it left files behind")
	}
}

func TestStartedSessionsKnowWhatTheyreFor(t *testing.T) {
	for id, want := range map[string]string{"idea-abcdefgh": "export DOCKET_IDEA='idea-abcdefgh' DOCKET_RUN='n'", "help-abcdefgh": "export DOCKET_HELP='help-abcdefgh' DOCKET_RUN='n'"} {
		if s := Script(StartOpts{Name: "n", Idea: id, Cwd: "/w"}, "claude", "p", "x"); !strings.Contains(s, want) {
			t.Errorf("%s: %s", id, s)
		}
	}
	for name, ok := range map[string]bool{"help-abcdefgh-2": true, "idea-abcdefgh": true, "lead-site": false, "help-abcdefgh; rm": false, "helper": false} {
		if runOK.MatchString(name) != ok {
			t.Errorf("stopping %q: allowed = %v", name, !ok)
		}
	}
}

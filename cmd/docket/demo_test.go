package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/server"
	"github.com/blobspire/docket/internal/sessions"
	"github.com/blobspire/docket/internal/store"
)

// The demo calls the docket binary in place of the claude CLI; here that
// binary is the test itself.
func TestMain(m *testing.M) {
	// Never the machine's real tmux (Tmux() falls back to absolute paths).
	sessions.TmuxPath = "/nonexistent/docket-test-tmux"

	// demo-model: the demo's pretend agent. DOCKET_TEST_AS_DOCKET: the
	// server's docket, behind sync_test.go's fake ssh.
	if len(os.Args) > 1 && os.Args[1] == "demo-model" || os.Getenv("DOCKET_TEST_AS_DOCKET") == "1" {
		os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// The demo is a whole loop: an answer reaches its pretend agent, which closes
// the item; a typed idea is routed, researched, proposed and built.
func TestDemoAgentsAnswerAndBuild(t *testing.T) {
	dir := t.TempDir()
	for k, v := range map[string]string{"HOME": dir, "DOCKET_HOME": filepath.Join(dir, "agent"), "CLAUDE_CONFIG_DIR": filepath.Join(dir, "claude"), "PATH": "/usr/bin:/bin"} {
		t.Setenv(k, v)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	post, err := openDemoPost(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	defer post.Close()
	s, err := openDemo(dir, "127.0.0.1:0", exe, post)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st := s.Store()
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { s.Run(ctx); close(ran) }()
	defer func() { cancel(); <-ran }()
	go demoAgents(ctx, s, post, demoPace{work: 10 * time.Millisecond, research: 10 * time.Millisecond})

	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			if ok() {
				return
			}
		}
		t.Fatalf("never happened: %s", what)
	}

	if err := s.Decide("dk-ship0003", server.Action{Kind: "choose", Option: 0}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddDictation(store.Dictation{ID: "dict-test0001", Source: "text", Status: store.DictSent, Text: "Text me when the tomatoes need water. Not at night."}); err != nil {
		t.Fatal(err)
	}
	until("the answered item is closed", func() bool { it, _, _ := st.GetItem("dk-ship0003"); return it.Status == "done" })

	var idea store.Idea
	status := func(want string) func() bool {
		return func() bool {
			l, _ := st.IdeasOf("dict-test0001")
			if len(l) == 1 {
				idea = l[0]
			}
			return idea.Status == want
		}
	}
	until("the idea is proposed", status(store.IdeaProposed))
	if idea.Project != "greenhouse" || idea.Title != "Text me when the tomatoes need water" || idea.Machine != "homelab" {
		t.Fatalf("idea = %+v", idea)
	}
	if err := s.Decide(idea.ItemID, server.Action{Kind: "choose", Option: 0}); err != nil {
		t.Fatal(err)
	}
	until("the idea is built", status(store.IdeaBuilt))
	if n, err := s.ProposeRules(ctx); n != 1 || err != nil {
		t.Fatalf("proposed %d rules, %v", n, err)
	}

	// Mail is read, sorted and drafted through docket's own email code.
	thread := func(addr string) store.EmailThread {
		l, _ := st.OpenReplyThreads()
		for _, x := range l {
			if x.From.Email == addr {
				return x
			}
		}
		return store.EmailThread{}
	}
	draft := func(addr string) store.Draft { d, _ := st.LatestDraft(thread(addr).ID); return d }
	want := map[string]int{}
	for _, m := range demoMails {
		want[m.verdict]++
	}
	until("the replies are drafted", func() bool {
		l, _ := st.OpenReplyThreads()
		n := 0
		for _, x := range l {
			if _, ok := st.LatestDraft(x.ID); ok {
				n++
			}
		}
		return n == want["reply"]
	})
	if p, _ := st.LastPass(); p.Reply != want["reply"] || p.Digest != want["digest"] || p.Skip != want["skip"] || p.Error != "" {
		t.Fatalf("pass = %+v, want %v", p, want)
	}

	// A sent reply reaches the pretend mail server, and only that.
	rosa := thread("rosa@hillstreet.example")
	if _, err := s.QueueSend(rosa.ID, draft("rosa@hillstreet.example").Version, "reply"); err != nil {
		t.Fatal(err)
	}
	until("the reply is sent", func() bool { it, _, _ := st.GetItem(rosa.ItemID); return it.Status == "done" })
	if m := post.smtp.Messages(); len(m) != 1 || len(m[0].To) != 1 || m[0].To[0] != "rosa@hillstreet.example" {
		t.Fatalf("sent %+v", m)
	}

	// An email that asks for work gets a plan; once it's built, the reply says so.
	theo := func() string { id, _ := st.ThreadIdea(thread("theo@cornercafe.example").ID); return id }
	until("the work it asks for is proposed", func() bool { return theo() != "" })
	i, _, _ := st.GetIdea(theo())
	if err := s.Decide(i.ItemID, server.Action{Kind: "choose", Option: 0}); err != nil {
		t.Fatal(err)
	}
	until("the reply says it's live", func() bool {
		return strings.Contains(draft("theo@cornercafe.example").HTML, "live: your order page now shows")
	})

	if err := post.deliver(demoLateMail, time.Now()); err != nil {
		t.Fatal(err)
	}
	s.CheckEmailNow()
	until("new mail is found", func() bool { return draft(demoLateMail.addr).Version == 1 })
}

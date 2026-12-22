package main

import (
	"context"
	"github.com/blobspire/docket/internal/testguard"
	"os"
	"os/exec"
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
	os.Exit(testguard.Main(m)) // no test runs the real claude, tmux, ssh or systemctl
}

// startDemo runs a demo whose pretend agents take no time.
func startDemo(t *testing.T) (*server.Server, *demoPost, context.Context) {
	t.Helper()
	dir := t.TempDir()
	for k, v := range demoEnv(dir) {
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
	t.Cleanup(post.Close)
	s, err := openDemo(dir, "127.0.0.1:0", exe, post)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { s.Run(ctx); close(ran) }()
	t.Cleanup(func() { cancel(); <-ran; s.Close() })
	go demoAgents(ctx, s, post, demoPace{work: 10 * time.Millisecond, research: 10 * time.Millisecond})
	return s, post, ctx
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never happened: %s", what)
}

// The demo is a whole loop: an answer reaches its pretend agent, which closes
// the item; a typed idea is routed, researched, proposed and built.
func TestDemoAgentsAnswerAndBuild(t *testing.T) {
	s, post, ctx := startDemo(t)
	st := s.Store()
	if err := s.Decide("dk-ship0003", server.Action{Kind: "choose", Option: 0}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddDictation(store.Dictation{ID: "dict-test0001", Source: "text", Status: store.DictSent, Text: "Text me when the tomatoes need water. Not at night."}); err != nil {
		t.Fatal(err)
	}
	until(t, "the answered item is closed", func() bool { it, _, _ := st.GetItem("dk-ship0003"); return it.Status == "done" })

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
	until(t, "the idea is proposed", status(store.IdeaProposed))
	if idea.Project != "greenhouse" || idea.Title != "Text me when the tomatoes need water" || idea.Machine != "homelab" {
		t.Fatalf("idea = %+v", idea)
	}
	if err := s.Decide(idea.ItemID, server.Action{Kind: "choose", Option: 0}); err != nil {
		t.Fatal(err)
	}
	until(t, "the idea is built", status(store.IdeaBuilt))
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
	until(t, "the replies are drafted", func() bool {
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
	until(t, "the reply is sent", func() bool { it, _, _ := st.GetItem(rosa.ItemID); return it.Status == "done" })
	if m := post.smtp.Messages(); len(m) != 1 || len(m[0].To) != 1 || m[0].To[0] != "rosa@hillstreet.example" {
		t.Fatalf("sent %+v", m)
	}

	// An email that asks for work gets a plan; once it's built, the reply says so.
	theo := func() string { id, _ := st.ThreadIdea(thread("theo@cornercafe.example").ID); return id }
	until(t, "the work it asks for is proposed", func() bool { return theo() != "" })
	i, _, _ := st.GetIdea(theo())
	if err := s.Decide(i.ItemID, server.Action{Kind: "choose", Option: 0}); err != nil {
		t.Fatal(err)
	}
	until(t, "the reply says it's live", func() bool {
		return strings.Contains(draft("theo@cornercafe.example").HTML, "live: your order page now shows")
	})

	if err := post.deliver(demoLateMail, time.Now()); err != nil {
		t.Fatal(err)
	}
	s.CheckEmailNow()
	until(t, "new mail is found", func() bool { return draft(demoLateMail.addr).Version == 1 })
}

// A question about an item is answered on it, by the agent that filed it or
// by a new one, and never taken for your answer to the item.
func TestDemoAgentsAnswerQuestions(t *testing.T) {
	s, _, _ := startDemo(t)
	st := s.Store()
	ask := func(id, q string) {
		t.Helper()
		it, ok, err := st.GetItem(id)
		if err != nil || !ok {
			t.Fatalf("%s: %v %v", id, ok, err)
		}
		if err := s.Ask(it, "", q, "", false); err != nil {
			t.Fatal(err)
		}
	}
	answers := func(id string, n int) []store.Talk {
		t.Helper()
		var got []store.Talk
		until(t, "an answer on "+id, func() bool {
			talk, _ := st.TalkOn(id)
			got = nil
			for _, m := range talk {
				if m.Who == "you" && m.Status != store.AskAnswered {
					return false
				}
				if m.Who == "agent" {
					got = append(got, m)
				}
			}
			return len(got) == n
		})
		return got
	}

	ask("dk-ship0003", "What could go wrong?")
	if a := answers("dk-ship0003", 1)[0]; a.Via != store.ViaOwn || a.Machine != "macbook" || a.Text != demoAnswer {
		t.Fatalf("its own agent's answer: %+v", a)
	}
	if it, _, _ := st.GetItem("dk-ship0003"); it.Status != "open" {
		t.Fatalf("asking about it closed it: %s", it.Status)
	}

	ask("dk-rule0061", "Where does this come from?") // no agent filed it
	ask("dk-rule0061", "And is it worth having?")
	a := answers("dk-rule0061", 1)
	ask("dk-rule0061", "Thanks. Anything else?")
	a = append(a, answers("dk-rule0061", 2)[1])
	hs, _ := st.HelpersOn("dk-rule0061")
	if len(hs) != 1 || hs[0].Machine != "homelab" || a[0].Via != hs[0].ID || a[1].Via != hs[0].ID || a[1].Machine != "homelab" {
		t.Fatalf("the new agent: %+v, its answers: %+v", hs, a)
	}

	// Only the email agent takes questions about an email, or about work one
	// asks for, until you approve the work: then whoever builds it does too.
	thread := func() store.EmailThread {
		l, _ := st.OpenReplyThreads()
		for _, x := range l {
			if x.From.Email == "theo@cornercafe.example" {
				return x
			}
		}
		return store.EmailThread{}
	}
	var idea string
	until(t, "the work an email asks for is proposed", func() bool { idea, _ = st.ThreadIdea(thread().ID); return idea != "" })
	reply := thread().ItemID
	i, _, _ := st.GetIdea(idea)
	for _, id := range []string{reply, i.ItemID} {
		ask(id, "Is this worth doing?")
		if a := answers(id, 1)[0]; a.Via != store.ViaEmail || a.Text != demoMailAnswer {
			t.Fatalf("the email agent's answer: %+v", a)
		}
		if it, _, _ := st.GetItem(id); it.Status != "open" {
			t.Fatalf("asking about it closed it: %s", it.Status)
		}
	}
	if err := s.Decide(i.ItemID, server.Action{Kind: "choose", Option: 0}); err != nil {
		t.Fatal(err)
	}
	until(t, "it's built", func() bool { i, _, _ := st.GetIdea(idea); return i.Status == store.IdeaBuilt })
	ask(i.ItemID, "Is it live?")
	if a := answers(i.ItemID, 2)[1]; a.Via != store.ViaOwn || a.Machine != "macbook" {
		t.Fatalf("the answer of the agent that built it: %+v", a)
	}
}

// Nothing docket does in a demo can start a session on this computer, even
// where claude and tmux are installed for everyone.
func TestDemoStartsNoRealSession(t *testing.T) {
	startDemo(t)
	dir := os.Getenv("HOME")
	for _, name := range []string{"claude", "tmux"} {
		if p, err := exec.LookPath(name); err != nil || p != filepath.Join(dir, "bin", name) {
			t.Fatalf("%s is %s (%v), not the demo's stand-in", name, p, err)
		}
	}
	// (TestMain points tmux nowhere; here the demo's stand-in is the one found.)
	was := sessions.TmuxPath
	sessions.TmuxPath = ""
	defer func() { sessions.TmuxPath = was }()
	err := sessions.Start(sessions.StartOpts{Name: "help-aaaaaaaa-1", Cwd: dir, Idea: "help-aaaaaaaa", Prompt: "x", Home: dir})
	if err == nil || !strings.Contains(err.Error(), "the demo starts no sessions") {
		t.Fatalf("starting one: %v", err)
	}
}

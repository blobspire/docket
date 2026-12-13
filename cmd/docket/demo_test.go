package main

import (
	"context"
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
	if len(os.Args) > 1 && os.Args[1] == "demo-model" {
		os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// startDemo runs a demo whose pretend agents take no time.
func startDemo(t *testing.T) (*server.Server, context.Context) {
	t.Helper()
	dir := t.TempDir()
	for k, v := range demoEnv(dir) {
		t.Setenv(k, v)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s, err := openDemo(dir, "127.0.0.1:0", exe)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { s.Run(ctx); close(ran) }()
	t.Cleanup(func() { cancel(); <-ran; s.Close() })
	go demoAgents(ctx, s, demoPace{work: 10 * time.Millisecond, research: 10 * time.Millisecond})
	return s, ctx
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
	s, ctx := startDemo(t)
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
}

// A question about an item is answered on it, by the agent that filed it or
// by a new one, and never taken for your answer to the item.
func TestDemoAgentsAnswerQuestions(t *testing.T) {
	s, _ := startDemo(t)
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
}

// Nothing docket does in a demo can start a session on this computer, even
// where claude and tmux are installed for everyone.
func TestDemoStartsNoRealSession(t *testing.T) {
	s, _ := startDemo(t)
	_ = s
	dir := os.Getenv("HOME")
	for _, name := range []string{"claude", "tmux"} {
		if p, err := exec.LookPath(name); err != nil || p != filepath.Join(dir, "bin", name) {
			t.Fatalf("%s is %s (%v), not the demo's stand-in", name, p, err)
		}
	}
	err := sessions.Start(sessions.StartOpts{Name: "help-aaaaaaaa-1", Cwd: dir, Idea: "help-aaaaaaaa", Prompt: "x", Home: dir})
	if err == nil || !strings.Contains(err.Error(), "the demo starts no sessions") {
		t.Fatalf("starting one: %v", err)
	}
}

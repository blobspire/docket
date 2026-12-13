package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/server"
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
	s, err := openDemo(dir, "127.0.0.1:0", exe)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st := s.Store()
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { s.Run(ctx); close(ran) }()
	defer func() { cancel(); <-ran }()
	go demoAgents(ctx, s, demoPace{work: 10 * time.Millisecond, research: 10 * time.Millisecond})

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
}

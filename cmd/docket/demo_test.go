package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/server"
)

// The demo is a whole loop: an answer reaches the pretend agent, which closes
// the item and says what it did.
func TestDemoAgentTakesAnAnswerAndClosesTheItem(t *testing.T) {
	dir := t.TempDir()
	for k, v := range map[string]string{"HOME": dir, "DOCKET_HOME": filepath.Join(dir, "agent"), "CLAUDE_CONFIG_DIR": filepath.Join(dir, "claude")} {
		t.Setenv(k, v)
	}
	s, err := openDemo(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { s.Run(ctx); close(ran) }()
	defer func() { cancel(); <-ran }()
	go demoAgent(ctx, s.Store())

	if err := s.Decide(demoID(1), server.Action{Kind: "choose", Option: 0}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(45 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if it, _, _ := s.Store().GetItem(demoID(1)); it.Status == "done" {
			return
		}
	}
	it, _, _ := s.Store().GetItem(demoID(1))
	t.Fatalf("status = %s", it.Status)
}

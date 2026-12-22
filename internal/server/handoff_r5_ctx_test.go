package server

import (
	"os"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/record"
)

// Writes a real context.json with an item moved pa -> pc (key ci), for the
// CLI upgrade/rollback check (R5CTX=<path>).
func TestRound5WriteMovedContext(t *testing.T) {
	out := os.Getenv("KT_N")
	if out == "" {
		t.Skip("KT_N=<path>")
	}
	e := newEnv(t, "")
	for _, p := range []string{"pa", "pc"} {
		e.s.st.EnsureProject(p, "")
	}
	liveSession(e, "s1")
	sendAt(t, e, record.Record{Event: "cli.file", SessionID: "s1", Cwd: "/d", Item: &record.Item{ID: "dk-r5cx0001", Kind: "human_task", Title: "A", Project: "pa", Explicit: true, Key: "ci"}}, time.Now().Add(-2*time.Hour))
	if err := e.s.Decide("dk-r5cx0001", Action{Kind: "reclassify", Project: "pc"}); err != nil {
		t.Fatal(err)
	}
	data, err := e.s.ContextFor("box")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(out, data, 0o644)
}

package server

import (
	"testing"
	"time"

	"github.com/blobspire/docket/internal/record"
)

// An open item filed in pa and moved to pc; another open in pb, newer.
// done --key ci --project pa: the server closes the moved one by its key
// (key:pa:ci), and KeyTarget picks the same one.
func TestKeyTargetMovedOpenItem(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		e := newEnv(t, "")
		for _, p := range []string{"pa", "pb", "pc"} {
			e.s.st.EnsureProject(p, "")
		}
		liveSession(e, "s1")
		liveSession(e, "s2")
		now := time.Now()
		sendAt(t, e, record.Record{Event: "cli.file", SessionID: "s2", Cwd: "/d", Item: &record.Item{ID: "dk-mv000001", Kind: "human_task", Title: "A", Project: "pa", Explicit: true, Key: "ci"}}, now.Add(-70*time.Hour))
		if err := e.s.Decide("dk-mv000001", Action{Kind: "reclassify", Project: "pc"}); err != nil {
			t.Fatal(err)
		}
		sendAt(t, e, record.Record{Event: "cli.file", SessionID: "s2", Cwd: "/d", Item: &record.Item{ID: "dk-mv000002", Kind: "human_task", Title: "B", Project: "pb", Explicit: true, Key: "ci"}}, now.Add(-30*time.Hour))
		c := machineContext(t, e)
		local, ok := c.KeyTarget("ci", "pa", explicit, "s1", "/d")
		sendAt(t, e, record.Record{Event: "cli.done", SessionID: "s1", Cwd: "/d", Done: &record.Done{Key: "ci", Project: "pa", Explicit: explicit}}, now)
		closed := ""
		for _, id := range []string{"dk-mv000001", "dk-mv000002"} {
			if it, _, _ := e.s.st.GetItem(id); it.Status == "done" {
				closed = id
			}
		}
		if closed != local.ID || ok != (closed != "") {
			t.Errorf("explicit=%v: KeyTarget %q %v; the server closed %q", explicit, local.ID, ok, closed)
		}
	}
}

package server

// Round 4: docket list (Context.Merged with a local re-filing, then a local
// done --key) against the server's ingest, with moved items.

import (
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/agentctx"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

func TestRound4MergedFuzz(t *testing.T) {
	n := 100
	if v, err := strconv.Atoi(os.Getenv("KT_N")); err == nil {
		n = v
	}
	fails := 0
	for sc := 0; sc < n && fails < 10; sc++ {
		seed := int64(7000 + sc)
		r := rand.New(rand.NewSource(seed))
		e := newEnv(t, "")
		st := e.s.st
		for _, p := range []string{"pa", "pb", "pc"} {
			st.EnsureProject(p, "")
		}
		liveSession(e, "s1")
		liveSession(e, "s2")
		pick := func(xs ...string) string { return xs[r.Intn(len(xs))] }
		now := time.Now()
		var log []string
		for i := 0; i < 1+r.Intn(4); i++ {
			id := fmt.Sprintf("dk-mf%02d%04d", i, sc)
			sid, proj, key := pick("s1", "s2"), pick("pa", "pb", "pc"), pick("ci", "ci", "other")
			sendAt(t, e, record.Record{Event: "cli.file", SessionID: sid, Cwd: "/d1", Item: &record.Item{ID: id, Kind: "human_task", Title: id, Project: proj, Explicit: true, Key: key}}, now.Add(-time.Duration(10+r.Intn(500))*time.Minute))
			if _, ok, _ := st.GetItem(id); !ok {
				log = append(log, id+" merged on file")
				continue
			}
			moved := ""
			if r.Intn(2) == 0 {
				moved = pick("pa", "pb", "pc")
				e.s.Decide(id, Action{Kind: "reclassify", Project: moved})
			}
			it, _, _ := st.GetItem(id)
			log = append(log, fmt.Sprintf("%s sid=%s proj=%s key=%s moved=%q -> project=%s dk=%s status=%s", id, sid, proj, key, moved, it.Project, it.DedupeKey, it.Status))
		}
		c := machineContext(t, e)
		// A local re-filing, not yet synced.
		rp := pick("pa", "pb", "pc")
		rid := fmt.Sprintf("dk-mfrf%04d", sc)
		rec := fmt.Sprintf("01ZZZZZZZZZZZZZZZZZZZZ%04d", sc)
		o := agentctx.Overlay{Filed: []agentctx.Item{{ID: rid, Title: "again", Kind: "human_task", Project: rp, Key: "ci", SessionID: "s1", CreatedAt: now.Unix(), Record: rec, ByRecord: true, Seq: 1}}}
		m := c.Merged(o)
		sendAt(t, e, record.Record{Event: "cli.file", SessionID: "s1", Cwd: "/d1", Item: &record.Item{ID: rid, Kind: "human_task", Title: "again", Project: rp, Explicit: true, Key: "ci"}}, now)
		srv := machineContext(t, e)
		ids := func(xs []agentctx.Item, resolve bool) []string {
			var out []string
			for _, x := range xs {
				id := x.ID
				if resolve {
					if it, ok, _ := st.ResolveItem(id); ok {
						id = it.ID
					}
				}
				out = append(out, id)
			}
			slices.Sort(out)
			return out
		}
		got, want := ids(m.Open, true), ids(srv.Open, false)
		if !slices.Equal(got, want) {
			fails++
			t.Errorf("seed %d: refile ci in %s: docket list %v, server %v\n  %s", seed, rp, got, want, fuzzJoin(log))
			continue
		}
		// docket done --key ci --project <q> (explicit) on the merged view.
		q := pick("pa", "pb", "pc")
		tg, ok := m.KeyTarget("ci", q, true, "s1", "/d1")
		cl := agentctx.Closed{RecordID: rec + "Z", At: now.Unix()}
		if ok {
			cl.ID = tg.ID
		} else {
			cl.Key, cl.Project = "ci", q
		}
		o.Closed = append(o.Closed, cl)
		m2 := c.Merged(o)
		sendAt(t, e, record.Record{Event: "cli.done", SessionID: "s1", Cwd: "/d1", Done: &record.Done{Key: "ci", Project: q, Explicit: true}}, now)
		srv2 := machineContext(t, e)
		got, want = ids(m2.Open, true), ids(srv2.Open, false)
		if !slices.Equal(got, want) {
			fails++
			t.Errorf("seed %d: refile ci in %s, done --key ci --project %s (KeyTarget %q %v): docket list %v, server %v\n  %s", seed, rp, q, tg.ID, ok, got, want, fuzzJoin(log))
		}
	}
}

var _ = store.Unsorted

// R4 Merged regression (seed 7002 of the fuzz, made deterministic): an item
// filed with --key ci in pa that Cole moved to pc. The agent files ci again
// in pc. The server merges it into the moved item (ingest: MovedByKey on a
// filing), but Merged's live() now matches only the key's project (pa), so
// docket list shows two items until the next sync. 8bb09cb matched by the
// item's project and got this case right (it got R3-5's pa case wrong).
func TestRound4MergedRefileInMovedToProject(t *testing.T) {
	e := newEnv(t, "")
	for _, p := range []string{"pa", "pc"} {
		e.s.st.EnsureProject(p, "")
	}
	liveSession(e, "s1")
	now := time.Now()
	sendAt(t, e, record.Record{Event: "cli.file", SessionID: "s1", Cwd: "/d", Item: &record.Item{ID: "dk-r4mv0001", Kind: "human_task", Title: "A", Project: "pa", Explicit: true, Key: "ci"}}, now.Add(-2*time.Hour))
	if err := e.s.Decide("dk-r4mv0001", Action{Kind: "reclassify", Project: "pc"}); err != nil {
		t.Fatal(err)
	}
	c := machineContext(t, e)
	o := agentctx.Overlay{Filed: []agentctx.Item{{ID: "dk-r4mv0002", Title: "A again", Kind: "human_task", Project: "pc", Key: "ci", SessionID: "s1", CreatedAt: now.Unix(), Record: "01ZZZZZZZZZZZZZZZZZZZZZZZZ", Seq: 1, ByRecord: true}}}
	sendAt(t, e, record.Record{Event: "cli.file", SessionID: "s1", Cwd: "/d", Item: &record.Item{ID: "dk-r4mv0002", Kind: "human_task", Title: "A again", Project: "pc", Explicit: true, Key: "ci"}}, now)
	if _, ok, _ := e.s.st.GetItem("dk-r4mv0002"); ok {
		t.Fatalf("the server made a second item")
	}
	m := c.Merged(o)
	var ids []string
	for _, x := range m.Open {
		ids = append(ids, x.ID+"@"+x.Project)
	}
	if len(m.Open) != 1 {
		t.Errorf("docket list shows %v for one server item (dk-r4mv0001@pc)", ids)
	}
}

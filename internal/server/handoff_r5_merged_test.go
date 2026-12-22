package server

// Round 5: Merged vs ingest, wider than TestRound4MergedFuzz: items in
// every status an agent's item can be in (open, answered, delivered,
// done, snoozed), moved or not (and moved back), re-filings from either
// session, one or two of them, in any project.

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
)

func TestRound5MergedFuzzWide(t *testing.T) {
	n := 200
	if v, err := strconv.Atoi(os.Getenv("KT_N")); err == nil {
		n = v
	}
	fails := 0
	for sc := 0; sc < n && fails < 10; sc++ {
		seed := int64(90000 + sc)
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
		for i := 0; i < 1+r.Intn(5); i++ {
			id := fmt.Sprintf("dk-mw%02d%04d", i, sc)
			sid, proj, key := pick("s1", "s2"), pick("pa", "pb", "pc"), pick("ci", "ci", "other")
			kind := pick("human_task", "ask")
			sendAt(t, e, record.Record{Event: "cli.file", SessionID: sid, Cwd: "/d1", Item: &record.Item{ID: id, Kind: kind, Title: id, Project: proj, Explicit: true, Key: key, Options: []string{"y", "n"}}}, now.Add(-time.Duration(10+r.Intn(500))*time.Minute))
			if _, ok, _ := st.GetItem(id); !ok {
				log = append(log, id+" merged on file")
				continue
			}
			moved := ""
			switch r.Intn(4) {
			case 0, 1:
				moved = pick("pa", "pb", "pc")
				e.s.Decide(id, Action{Kind: "reclassify", Project: moved})
			case 2:
				moved = pick("pa", "pb", "pc")
				e.s.Decide(id, Action{Kind: "reclassify", Project: moved})
				e.s.Decide(id, Action{Kind: "reclassify", Project: proj}) // and back
				moved += "->" + proj
			}
			state := pick("open", "open", "answered", "delivered", "done", "snoozed")
			switch state {
			case "answered", "delivered":
				if kind == "ask" {
					e.s.Decide(id, Action{Kind: "choose", Option: 0})
				} else {
					e.s.Decide(id, Action{Kind: "handoff"})
				}
				if state == "delivered" {
					confirmAnswer(t, e, id)
				}
			case "done":
				e.s.Decide(id, Action{Kind: "done"})
			case "snoozed":
				e.s.Decide(id, Action{Kind: "snooze", Until: now.Add(time.Hour)})
			}
			it, _, _ := st.GetItem(id)
			log = append(log, fmt.Sprintf("%s sid=%s proj=%s key=%s moved=%q -> project=%s dk=%s status=%s pinned=%q", id, sid, proj, key, moved, it.Project, it.DedupeKey, it.Status, it.Pinned))
		}
		c := machineContext(t, e)
		o := agentctx.Overlay{}
		var refs []record.Record
		for j := 0; j < 1+r.Intn(2); j++ {
			rp, rs := pick("pa", "pb", "pc"), pick("s1", "s2")
			rid := fmt.Sprintf("dk-mwrf%d%04d", j, sc)
			rec := fmt.Sprintf("01ZZZZZZZZZZZZZZZZZZZZ%d%03d", j, sc%1000)
			o.Filed = append(o.Filed, agentctx.Item{ID: rid, Title: "again", Kind: "human_task", Project: rp, Key: "ci", SessionID: rs, CreatedAt: now.Unix(), Record: rec, ByRecord: true, Seq: int64(j + 1)})
			refs = append(refs, record.Record{Event: "cli.file", SessionID: rs, Cwd: "/d1", Item: &record.Item{ID: rid, Kind: "human_task", Title: "again", Project: rp, Explicit: true, Key: "ci"}})
			log = append(log, fmt.Sprintf("refile %s from %s in %s", rid, rs, rp))
		}
		m := c.Merged(o)
		for _, rr := range refs {
			sendAt(t, e, rr, now)
		}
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
			t.Errorf("seed %d: docket list %v, server %v\n  %s", seed, got, want, fuzzJoin(log))
		}
	}
}

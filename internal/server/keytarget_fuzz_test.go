package server

// KeyTarget (what docket list hides after docket done --key) against the
// server's real ingest over many random shapes (review round 2 of PR #42).
// The suite runs a few seeds of each (the server package is slow under
// -race); KT_N=<n> runs n, as the reviews did (1500 each, all clean).

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/agentctx"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// With items moved to other projects.
func TestKeyTargetFuzz(t *testing.T) { keyTargetFuzz(t, 20, 1, true) }

var keyTargetFuzzCfg = ""

// On a shared machine (keys scoped by machine).
func TestKeyTargetFuzzShared(t *testing.T) {
	keyTargetFuzzCfg = "person = \"Cole\"\n[[machine]]\nname = \"box\"\nmode = \"local\"\nshared = true\nprojects = [\"pa\", \"pb\", \"pc\"]\n"
	defer func() { keyTargetFuzzCfg = "" }()
	keyTargetFuzz(t, 10, 5000, false)
}

// Without moves: the delivered items, the 30-day window, the folder fallback.
func TestKeyTargetFuzzNoMoves(t *testing.T) { keyTargetFuzz(t, 20, 1000, false) }

func keyTargetFuzz(t *testing.T, n int, seed0 int64, moves bool) {
	if v, err := strconv.Atoi(os.Getenv("KT_N")); err == nil {
		n = v
	}
	fails := 0
	for sc := 0; sc < n && fails < 15; sc++ {
		seed := seed0 + int64(sc)
		r := rand.New(rand.NewSource(seed))
		e := newEnv(t, keyTargetFuzzCfg)
		st := e.s.st
		for _, p := range []string{"pa", "pb", "pc"} {
			st.EnsureProject(p, "")
		}
		liveSession(e, "s1")
		liveSession(e, "s2")
		st.PatchSession("se", store.SessionPatch{Machine: store.Str("box"), State: store.Str("ended")})
		st.PatchSession("se2", store.SessionPatch{Machine: store.Str("box"), State: store.Str("ended")})
		pick := func(xs ...string) string { return xs[r.Intn(len(xs))] }
		now := time.Now()
		var log []string
		nItems := 1 + r.Intn(4)
		for i := 0; i < nItems; i++ {
			id := fmt.Sprintf("dk-fz%02d%04d", i, sc%10000)
			sid := pick("s1", "s2", "se", "se2", "")
			proj := pick("pa", "pb", "")
			key := pick("ci", "ci", "ci", "other")
			cwd := pick("/d1", "/d1", "/d2")
			state := pick("open", "answered", "delivered", "delivered")
			created := now.Add(-time.Duration(1+r.Intn(5000)) * time.Minute)
			sendAt(t, e, record.Record{Event: "cli.file", SessionID: sid, Cwd: cwd, Item: &record.Item{ID: id, Kind: "ask", Title: id, Project: proj, Explicit: proj != "", Key: key, Options: []string{"y", "n"}}}, created)
			it, ok, _ := st.GetItem(id)
			if !ok {
				log = append(log, id+": merged/not filed")
				continue
			}
			moved := ""
			if moves && r.Intn(4) == 0 {
				moved = pick("pb", "pc")
				e.s.Decide(id, Action{Kind: "reclassify", Project: moved})
			}
			upd := ""
			if state != "open" && it.Status == "open" {
				if err := e.s.Decide(id, Action{Kind: "choose", Option: 0}); err != nil {
					log = append(log, id+": choose: "+err.Error())
				}
				if state == "delivered" {
					for _, d := range deliveriesOf(t, e, id, "answer", "pending") {
						st.DB.Exec(`UPDATE deliveries SET status='sent', sent_at=? WHERE id=?`, time.Now().Unix(), d.ID)
						st.ConfirmDelivery(d.Nonce)
					}
					ago := []time.Duration{time.Hour, 3 * 24 * time.Hour, 10 * 24 * time.Hour, 40 * 24 * time.Hour}[r.Intn(4)]
					st.DB.Exec(`UPDATE items SET updated_at=? WHERE id=?`, now.Add(-ago).Unix(), id)
					upd = ago.String()
				}
			}
			it, _, _ = st.GetItem(id)
			log = append(log, fmt.Sprintf("%s sid=%q proj=%q key=%s cwd=%s status=%s moved=%q upd=%s created=-%s dk=%q", id, sid, proj, key, cwd, it.Status, moved, upd, now.Sub(created).Round(time.Minute), it.DedupeKey))
		}
		qProj := pick("", "", "pa", "pb", "pc")
		qExp := qProj != "" && r.Intn(2) == 0
		qSid := pick("s1", "s3")
		qCwd := pick("/d1", "/d1", "/d2")
		c := machineContext(t, e)
		local, ok := c.KeyTarget("ci", qProj, qExp, qSid, qCwd)
		before := map[string]string{}
		rows, _ := st.DB.Query(`SELECT id, status FROM items`)
		for rows.Next() {
			var id, s string
			rows.Scan(&id, &s)
			before[id] = s
		}
		rows.Close()
		sendAt(t, e, record.Record{Event: "cli.done", SessionID: qSid, Cwd: qCwd, Done: &record.Done{Key: "ci", Project: qProj, Explicit: qExp}}, time.Now())
		closed := ""
		for id, was := range before {
			if it, _, _ := st.GetItem(id); was != "done" && it.Status == "done" {
				closed = id
			}
		}
		if closed != local.ID || ok != (closed != "") {
			fails++
			t.Errorf("seed %d: done --key ci project=%q explicit=%v sid=%s cwd=%s: KeyTarget %q %v, server closed %q\n  items:\n    %s\n  ctx open=%v delivered=%v", seed, qProj, qExp, qSid, qCwd, local.ID, ok, closed, fuzzJoin(log), fuzzBrief(c.Open), fuzzBrief(c.Delivered))
		}
	}
}

func fuzzJoin(xs []string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += "\n    "
		}
		out += x
	}
	return out
}

func fuzzBrief(xs []agentctx.Item) string {
	out := "["
	for _, x := range xs {
		out += fmt.Sprintf(" %s(p=%s k=%s s=%s dir=%s end=%v)", x.ID, x.Project, x.Key, x.SessionID, x.Dir, x.Ended)
	}
	return out + " ]"
}

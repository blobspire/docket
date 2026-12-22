package mailbox

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Review a2: a delivery handed again (lost ack) while its first copy still
// waits in the inbox, Put racing a hook's Claim. Counts runs where the
// session got the same delivery id more than once in total.
func testPutClaimRace(t *testing.T, firstQuiet, againQuiet bool) {
	dup, runs := 0, 500
	for r := 0; r < runs; r++ {
		b := Box{Dir: t.TempDir()}
		d := Delivery{ID: "d1", SessionID: "s1", Nonce: "n", Text: "hi", Quiet: firstQuiet}
		if err := b.Put(d); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		got := 0
		var mu sync.Mutex
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			d2 := d
			d2.Quiet = againQuiet
			b.Put(d2)
		}()
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 3; i++ {
				ds, _ := b.Claim("s1")
				mu.Lock()
				got += len(ds)
				mu.Unlock()
			}
		}()
		close(start)
		wg.Wait()
		ds, _ := b.Claim("s1") // what a later hook takes
		got += len(ds)
		if got > 1 {
			dup++
		}
		os.RemoveAll(b.Dir)
	}
	t.Logf("quiet %v then %v: delivered twice in %d of %d runs", firstQuiet, againQuiet, dup, runs)
	if dup > 0 {
		t.Errorf("delivered twice in %d of %d runs", dup, runs)
	}
}

func TestPutRacesClaimQuietThenLoud(t *testing.T) { testPutClaimRace(t, true, false) }
func TestPutRacesClaimLoudThenQuiet(t *testing.T) { testPutClaimRace(t, false, true) }
func TestPutRacesClaimSameName(t *testing.T)      { testPutClaimRace(t, false, false) }

// Claim on a session nothing was ever put for leaves no lock file (hooks
// claim on every prompt), and GC never removes a lock someone holds: a
// locker waiting on a removed file locks the new one (review round 3).
func TestLockFiles(t *testing.T) {
	b := Box{Dir: t.TempDir()}
	b.Claim("s-empty")
	if ents, _ := os.ReadDir(filepath.Join(b.Dir, "locks")); len(ents) != 0 {
		t.Fatalf("an empty claim left %v", ents)
	}
	unlock := b.lock("s1")
	old := time.Now().Add(-30 * 24 * time.Hour)
	os.Chtimes(filepath.Join(b.Dir, "locks", "s1"), old, old)
	b.GC(7 * 24 * time.Hour)
	if _, err := os.Stat(filepath.Join(b.Dir, "locks", "s1")); err != nil {
		t.Fatal("GC removed a lock that was held")
	}
	got, released := make(chan bool), make(chan bool)
	go func() { u := b.lock("s1"); got <- true; u(); close(released) }()
	select {
	case <-got:
		t.Fatal("a second locker got the lock while the first held it")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	<-got
	<-released // (GC skips a lock still held: wait for the second locker to let go)
	// Unheld, old, and nothing in the box: collected.
	os.Chtimes(filepath.Join(b.Dir, "locks", "s1"), old, old)
	b.GC(7 * 24 * time.Hour)
	if _, err := os.Stat(filepath.Join(b.Dir, "locks", "s1")); err == nil {
		t.Fatal("an old unheld lock wasn't collected")
	}
}

// GC empties a claimed delivery after age but remembers it for Remember:
// handed out again long after (its item reopened), it isn't put back
// (review round 4 of PR #43).
func TestGCRemembersWhatWasDelivered(t *testing.T) {
	b := Box{Dir: t.TempDir()}
	d := Delivery{ID: "d1", SessionID: "s1", Nonce: "n", Text: "the answer"}
	b.Put(d)
	b.Claim("s1")
	p := filepath.Join(b.claimed("s1"), "d1.json")
	week := time.Now().Add(-8 * 24 * time.Hour)
	os.Chtimes(p, week, week)
	b.GC(7 * 24 * time.Hour)
	if info, err := os.Stat(p); err != nil || info.Size() != 0 {
		t.Fatalf("after a week: %v %v", info, err)
	}
	b.Put(d)
	if b.Pending("s1") {
		t.Fatal("put back after its claimed copy was emptied")
	}
	long := time.Now().Add(-Remember - time.Hour)
	os.Chtimes(p, long, long)
	b.GC(7 * 24 * time.Hour)
	if _, err := os.Stat(p); err == nil {
		t.Fatal("remembered past Remember")
	}
}

// A delivery that waited a week in the inbox is claimed whole even while a
// sync's GC runs, and unclaimed whole after one (review round 5 of PR #43:
// GC took its age from when it was put, and emptied it mid-claim).
func TestClaimOfAnOldDeliveryRacesGC(t *testing.T) {
	for r := 0; r < 300; r++ {
		b := Box{Dir: t.TempDir()}
		d := Delivery{ID: "d1", SessionID: "s1", Nonce: "n", Text: "the answer"}
		b.Put(d)
		week := time.Now().Add(-8 * 24 * time.Hour)
		os.Chtimes(filepath.Join(b.inbox("s1"), "d1.json"), week, week)
		var got []Delivery
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); got, _ = b.Claim("s1") }()
		go func() { defer wg.Done(); b.GC(7 * 24 * time.Hour) }()
		wg.Wait()
		if len(got) == 0 {
			got, _ = b.Claim("s1") // GC came first
		}
		if len(got) != 1 || got[0].Text != "the answer" {
			t.Fatalf("round %d: claimed %v", r, got)
		}
	}
}

func TestUnclaimAfterGC(t *testing.T) {
	b := Box{Dir: t.TempDir()}
	d := Delivery{ID: "d1", SessionID: "s1", Nonce: "n", Text: "the answer"}
	b.Put(d)
	week := time.Now().Add(-8 * 24 * time.Hour)
	os.Chtimes(filepath.Join(b.inbox("s1"), "d1.json"), week, week)
	ds, _ := b.Claim("s1")
	b.GC(7 * 24 * time.Hour) // handing it over failed meanwhile
	b.Unclaim("s1", ds)
	if got, _ := b.Claim("s1"); len(got) != 1 || got[0].Text != "the answer" {
		t.Fatalf("claimed again: %v", got)
	}
}

// GC running all the while never makes a claim come back empty (it removed
// the session's empty claimed dir between Claim's MkdirAll and its rename).
func TestClaimWhileGCRuns(t *testing.T) {
	b := Box{Dir: t.TempDir()}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				b.GC(7 * 24 * time.Hour)
			}
		}
	}()
	missed := 0
	for r := 0; r < 2000; r++ {
		id := fmt.Sprintf("d%d", r)
		b.Put(Delivery{ID: id, SessionID: "s1", Nonce: "n", Text: "x"})
		if got, _ := b.Claim("s1"); len(got) != 1 {
			missed++
		}
		os.Remove(filepath.Join(b.claimed("s1"), id+".json")) // leave the dir empty
	}
	close(stop)
	<-done
	if missed > 0 {
		t.Fatalf("%d of 2000 claims came back empty", missed)
	}
}

// Put back after a failed hand-over, a delivery has waited as long as it
// had (review round 6: the next sync's wake waits for WakeAfter).
func TestUnclaimKeepsTheWait(t *testing.T) {
	b := Box{Dir: t.TempDir()}
	b.Put(Delivery{ID: "d1", SessionID: "s1", Nonce: "n", Text: "x"})
	hour := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(b.inbox("s1"), "d1.json"), hour, hour)
	ds, _ := b.Claim("s1")
	b.Unclaim("s1", ds)
	if w := b.LoudWaiting("s1"); w < 59*time.Minute {
		t.Fatalf("waiting %v after the unclaim", w)
	}
}

// Handed out again while it still waits (round 7), it keeps its wait.
func TestPutAgainKeepsTheWait(t *testing.T) {
	b := Box{Dir: t.TempDir()}
	d := Delivery{ID: "d1", SessionID: "s1", Nonce: "n", Text: "x", Quiet: true}
	b.Put(d)
	hour := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(b.inbox("s1"), "d1.q.json"), hour, hour)
	d.Quiet = false
	b.Put(d)
	if w := b.LoudWaiting("s1"); w < 59*time.Minute {
		t.Fatalf("waiting %v after the second put", w)
	}
}

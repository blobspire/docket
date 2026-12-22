package mailbox

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Review a4: lockers on a session with no inbox (so dropLock may remove the
// file) racing dropLock: at most one holder at a time, and no locker gives
// up (returns the no-op unlock after 100 tries).
func TestRound4LockVsDropLock(t *testing.T) {
	for _, droppers := range []int{1, 2} {
		t.Run(map[int]string{1: "one-GC", 2: "two-GCs"}[droppers], func(t *testing.T) { round4LockVsDropLock(t, droppers) })
	}
}

func round4LockVsDropLock(t *testing.T, droppers int) {
	b := Box{Dir: t.TempDir()}
	var holders, maxHolders, gaveUp int32
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				u := b.lock("s1")
				h := atomic.AddInt32(&holders, 1)
				for {
					m := atomic.LoadInt32(&maxHolders)
					if h <= m || atomic.CompareAndSwapInt32(&maxHolders, m, h) {
						break
					}
				}
				// is the file we hold still at the path?
				if _, err := os.Stat(filepath.Join(b.Dir, "locks", "s1")); err != nil {
					atomic.AddInt32(&gaveUp, 1)
				}
				atomic.AddInt32(&holders, -1)
				u()
			}
		}()
	}
	var drops int64
	var dw sync.WaitGroup
	for g := 0; g < droppers; g++ {
		dw.Add(1)
		go func() {
			defer dw.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				b.dropLock("s1")
				atomic.AddInt64(&drops, 1)
			}
		}()
	}
	wg.Wait()
	close(stop)
	dw.Wait()
	mh, gu := atomic.LoadInt32(&maxHolders), atomic.LoadInt32(&gaveUp)
	t.Logf("max holders %d, held a file no longer at the path %d times, dropLock calls %d", mh, gu, atomic.LoadInt64(&drops))
	if mh > 1 || gu > 0 {
		t.Errorf("mutual exclusion broken")
	}
}

// Put/Claim racing GC with an aged lock file, many rounds: no duplicate, no loss.
func TestRound4PutClaimGC(t *testing.T) {
	for r := 0; r < 300; r++ {
		b := Box{Dir: t.TempDir()}
		os.MkdirAll(filepath.Join(b.Dir, "locks"), 0o700)
		p := filepath.Join(b.Dir, "locks", "s1")
		os.WriteFile(p, nil, 0o600)
		old := time.Now().Add(-30 * 24 * time.Hour)
		os.Chtimes(p, old, old)
		var wg sync.WaitGroup
		got := int32(0)
		wg.Add(3)
		go func() { defer wg.Done(); b.Put(Delivery{ID: "d1", SessionID: "s1", Text: "x"}) }()
		go func() { defer wg.Done(); b.GC(7 * 24 * time.Hour) }()
		go func() {
			defer wg.Done()
			for i := 0; i < 5; i++ {
				ds, _ := b.Claim("s1")
				atomic.AddInt32(&got, int32(len(ds)))
			}
		}()
		wg.Wait()
		b.Put(Delivery{ID: "d1", SessionID: "s1", Text: "x"}) // handed again
		ds, _ := b.Claim("s1")
		got += int32(len(ds))
		if got != 1 {
			t.Fatalf("round %d: claimed %d times", r, got)
		}
	}
}

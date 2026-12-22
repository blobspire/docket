package mailbox

import (
	"os"
	"sync"
	"testing"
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

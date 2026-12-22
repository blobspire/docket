package pushack

import (
	"sync"
	"testing"
	"time"
)

// A start handed out twice (once more after a lost reply, or by two
// overlapping syncs) runs once; both are acknowledged.
func TestStartRunsOnce(t *testing.T) {
	t.Setenv("DOCKET_HOME", t.TempDir())
	var mu sync.Mutex
	runs := 0
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ClaimStart("st-1") {
				mu.Lock()
				runs++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if runs != 1 {
		t.Fatalf("ran %d times", runs)
	}
	if _, s := Load().Pending(); len(s) != 1 || s[0] != "st-1" {
		t.Fatalf("pending starts %v", s)
	}
	// Acknowledged: forgotten, but still remembered as run.
	Sent(nil, []string{"st-1"})
	if _, s := Load().Pending(); len(s) != 0 {
		t.Fatalf("pending starts after Sent: %v", s)
	}
	if ClaimStart("st-1") {
		t.Fatal("ran again after its acknowledgement was sent")
	}
}

// Acknowledgements the server never records (an older server) are dropped
// after a week; so is the memory of a start that ran.
func TestOldAcknowledgementsAreDropped(t *testing.T) {
	t.Setenv("DOCKET_HOME", t.TempDir())
	old := time.Now().Add(-Keep - time.Hour).Unix()
	Update(func(s *State) {
		s.Deliveries["d-old"], s.Deliveries["d-new"] = old, time.Now().Unix()
		s.Ran["st-old"] = old
	})
	Received([]string{"d-2"})
	d, _ := Load().Pending()
	if len(d) != 2 || d[0] != "d-2" || d[1] != "d-new" {
		t.Fatalf("pending deliveries %v", d)
	}
	if _, ok := Load().Ran["st-old"]; ok {
		t.Fatal("a start from over a week ago is still remembered")
	}
}

// A delivery received here is known again for KeepGot, past its
// acknowledgement and the week the rest is kept (review round 3).
func TestDeliveryKnownLong(t *testing.T) {
	t.Setenv("DOCKET_HOME", t.TempDir())
	Received([]string{"d1"})
	Sent([]string{"d1"}, nil)
	if !Load().Has("d1") {
		t.Fatal("forgotten once acknowledged")
	}
	Update(func(s *State) { s.Got["d1"] = time.Now().Add(-30 * 24 * time.Hour).Unix() })
	if !Load().Has("d1") {
		t.Fatal("forgotten after a month")
	}
	Update(func(s *State) { s.Got["d1"] = time.Now().Add(-KeepGot - time.Hour).Unix() })
	if Load().Has("d1") {
		t.Fatal("kept past KeepGot")
	}
}

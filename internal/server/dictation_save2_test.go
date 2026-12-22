package server

import (
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/blobspire/docket/internal/store"
)

// Review round 14, S1: the same save_id sent twice at once (two tabs both sending what an
// earlier page left): kept once?
func TestTheSameSaveAtOnceIsKeptOnce(t *testing.T) {
	e := ideasEnv(t, "")
	dup := 0
	for i := 0; i < 40; i++ {
		id := fmt.Sprintf("dict-race%04d", i)
		if err := e.s.st.AddDictation(store.Dictation{ID: id, Source: "voice", Status: store.DictDraft, Text: "SAID"}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for k := 0; k < 2; k++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape("SAID MORE"), "came", url.QueryEscape("SAID"), "save_id", "s1")
			}()
		}
		wg.Wait()
		d, _, _ := e.s.st.GetDictation(id)
		if strings.Count(d.Text, "MORE") != 1 {
			dup++
			if dup == 1 {
				t.Logf("doubled: %q", d.Text)
			}
		}
	}
	if dup > 0 {
		t.Errorf("DUP: %d of 40 doubled", dup)
	}
}

// Review round 14, S2: a save with no save_id (a page loaded before the update, or a save it
// left in localStorage) sent again after its answer was lost.
func TestASaveWithoutAnIDSentAgainIsKeptOnce(t *testing.T) {
	e := ideasEnv(t, "")
	id := "dict-noid0001"
	if err := e.s.st.AddDictation(store.Dictation{ID: id, Source: "voice", Status: store.DictDraft, Text: "SAID"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape("SAID MORE"), "came", url.QueryEscape("SAID"))
	}
	d, _, _ := e.s.st.GetDictation(id)
	if strings.Count(d.Text, "MORE") != 1 {
		t.Errorf("DUP: %q", d.Text)
	}
}

// Review round 14: two different saves without an id are both kept.
func TestTwoSavesWithoutAnIDAreBothKept(t *testing.T) {
	e := ideasEnv(t, "")
	id := "dict-noid0002"
	if err := e.s.st.AddDictation(store.Dictation{ID: id, Source: "voice", Status: store.DictDraft, Text: "SAID"}); err != nil {
		t.Fatal(err)
	}
	form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape("SAID MORE"), "came", url.QueryEscape("SAID"))
	form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape("SAID MORE\n\nAND THIS"), "came", url.QueryEscape("SAID\n\nMORE"))
	if d, _, _ := e.s.st.GetDictation(id); !strings.Contains(d.Text, "AND THIS") {
		t.Errorf("the second save wasn't kept: %q", d.Text)
	}
}

// Review round 14, S0: the same save_id twice, one after the other, on a draft.
func TestTheSameSaveInTurnIsKeptOnce(t *testing.T) {
	e := ideasEnv(t, "")
	id := "dict-turn0001"
	if err := e.s.st.AddDictation(store.Dictation{ID: id, Source: "voice", Status: store.DictDraft, Text: "SAID"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r := form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape("SAID MORE"), "came", url.QueryEscape("SAID"), "save_id", "s1")
		t.Logf("%d %s; key=%q", r.Code, r.Body.String(), e.s.st.Get("dict:saved:"+id+":s1"))
	}
	d, _, _ := e.s.st.GetDictation(id)
	if strings.Count(d.Text, "MORE") != 1 {
		t.Errorf("DUP: %q", d.Text)
	}
}

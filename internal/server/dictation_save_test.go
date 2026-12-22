package server

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/store"
)

// What the pop-up adds to a draft before closing it goes after the words,
// whether they'd reached the pop-up or came while it was being closed.
func TestMergeAdded(t *testing.T) {
	for _, c := range []struct{ came, now, words, want string }{
		{"", "BUT KEEP", "", "BUT KEEP"},                                          // still transcribing
		{"", "BUT KEEP", "DELETE", "DELETE\n\nBUT KEEP"},                          // the words came meanwhile
		{"About:", "About: more", "About:\n\nDELETE", "About:\n\nDELETE\n\nmore"}, // typed before and since
		{"DELETE", "DELETE more", "DELETE", "DELETE more"},                        // nothing new came
		{"About:", "Changed", "About:\n\nDELETE", "Changed\n\nDELETE"},            // what was there was changed
		{"About", "Aboutness", "About\n\nDELETE", "Aboutness\n\nDELETE"},          // (not a word added after it)
	} {
		if got := mergeAdded(c.came, c.now, c.words); got != c.want {
			t.Errorf("mergeAdded(%q, %q, %q) = %q, want %q", c.came, c.now, c.words, got, c.want)
		}

	}
}

// Saving what was added works on a draft (or one being transcribed or that
// failed), and on nothing that's gone on since.
func TestSavingADraftsAdditions(t *testing.T) {
	e := ideasEnv(t, "")
	for _, c := range []struct{ status, want string }{
		{store.DictDraft, "SAID\n\nADDED"}, {store.DictTranscribing, "ADDED"}, {store.DictFailed, "SAID\n\nADDED"},
		{store.DictSent, ""}, {store.DictRouted, ""}, {store.DictDeleted, ""},
	} {
		id := "dict-save" + strings.ToLower(c.status[:4])
		text := "SAID"
		if c.status == store.DictTranscribing {
			text = ""
		}
		if err := e.s.st.AddDictation(store.Dictation{ID: id, Source: "voice", Status: c.status, Text: text}); err != nil {
			t.Fatal(err)
		}
		rec := form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape("ADDED"), "came", "")
		d, _, _ := e.s.st.GetDictation(id)
		if c.want == "" {
			if rec.Code == 200 || d.Text != text {
				t.Errorf("%s: %d, text %q", c.status, rec.Code, d.Text)
			}
			continue
		}
		if rec.Code != 200 || d.Text != c.want || d.Status != c.status {
			t.Errorf("%s: %d %s, now %s %q", c.status, rec.Code, rec.Body, d.Status, d.Text)
		}
	}
}

// A dictation whose transcription failed with nothing to show can be sent
// with what's typed in its place; without anything, it can't.
func TestSendingWhatsTypedForAFailedDictation(t *testing.T) {
	e := ideasEnv(t, "")
	for i, typed := range []string{"Typed instead", ""} {
		id := fmt.Sprintf("dict-failed%d", i)
		if err := e.s.st.AddDictation(store.Dictation{ID: id, Source: "voice", Status: store.DictFailed, Error: "speech-to-text: HTTP 500"}); err != nil {
			t.Fatal(err)
		}
		rec := form(e, "/dictation/"+id+"/do/send", "text", url.QueryEscape(typed))
		d, _, _ := e.s.st.GetDictation(id)
		if typed != "" && (rec.Code != 200 || d.Status != store.DictSent || d.Text != typed) || typed == "" && (rec.Code == 200 || d.Status != store.DictFailed) {
			t.Errorf("%q: %d %s, now %s %q", typed, rec.Code, rec.Body, d.Status, d.Text)
		}
	}
}

// Review round 13: a cut made while transcribing is kept, and an addition
// that happens to be how the words end is still added.
func TestMergeAddedCutsAndEndings(t *testing.T) {
	for _, c := range []struct{ name, came, now, words, want string }{
		{"cut after the words came", "About the login page and the header", "About the login page", "About the login page and the header\n\nDELETE THE OLD RUNS", "About the login page\n\nDELETE THE OLD RUNS"},
		{"an addition like the words' end", "", "runs", "DELETE THE OLD runs", "DELETE THE OLD runs\n\nruns"},
		{"an addition like the words' end, after typing", "Fix it", "Fix it please", "Fix it\n\nok please", "Fix it\n\nok please\n\nplease"},
	} {
		if got := mergeAdded(c.came, c.now, c.words); got != c.want {
			t.Errorf("%s: mergeAdded(%q, %q, %q) = %q, want %q", c.name, c.came, c.now, c.words, got, c.want)
		}
	}
}

// Review round 13: the same save sent again (a retry, or a later page),
// after the transcriber put its words after the first, is kept once.
func TestASaveSentAgainIsKeptOnce(t *testing.T) {
	e := ideasEnv(t, "")
	for i, c := range []struct{ came, now string }{{"", "BUT KEEP"}, {"typed", "typed and more"}} {
		id := []string{"dict-savea001", "dict-saveb001"}[i]
		if err := e.s.st.AddDictation(store.Dictation{ID: id, Source: "voice", Status: store.DictTranscribing, Text: c.came}); err != nil {
			t.Fatal(err)
		}
		send := func() int {
			return form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape(c.now), "came", url.QueryEscape(c.came), "save_id", "s1").Code
		}
		if code := send(); code != 200 {
			t.Fatalf("save: %d", code)
		}
		e.s.st.EditDictation(id, func(x *store.Dictation) error { // the words come
			x.Transcript, x.Text, x.Status = "SAID", joinText(x.Text, "SAID"), store.DictDraft
			return nil
		})
		d1, _, _ := e.s.st.GetDictation(id)
		if code := send(); code != 200 {
			t.Fatalf("sent again: %d", code)
		}
		if d2, _, _ := e.s.st.GetDictation(id); d2.Text != d1.Text {
			t.Errorf("sent again, %q became %q", d1.Text, d2.Text)
		}
	}
}

package server

// Review round 15: each test failed before its fix, or covers a rule no
// other test did.

import (
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/store"
)

// The database can't be written for a moment (disk full, locked past the
// busy timeout): a save must not be answered "ok" (the page then forgets
// what it kept in localStorage) when nothing was kept.
func TestASaveTheDatabaseCantWriteIsntOK(t *testing.T) {
	e := ideasEnv(t, "")
	id := "dict-zz15dbfl"
	if err := e.s.st.AddDictation(store.Dictation{ID: id, Source: "voice", Status: store.DictDraft, Text: "SAID"}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TRIGGER zz_kv_full BEFORE INSERT ON kv BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`,
		`CREATE TRIGGER zz_dict_full BEFORE UPDATE ON dictations BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`,
	} {
		if _, err := e.s.st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	rec := form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape("SAID MORE"), "came", url.QueryEscape("SAID"), "save_id", "s1")
	d, _, _ := e.s.st.GetDictation(id)
	t.Logf("answer %d %s; text %q", rec.Code, strings.TrimSpace(rec.Body.String()), d.Text)
	if rec.Code == 200 && !strings.Contains(d.Text, "MORE") {
		t.Errorf("answered ok, kept nothing: the page drops its copy and the words are lost")
	}
	// The disk has room again: the page would resend (it only does if it wasn't told ok).
	e.s.st.DB.Exec(`DROP TRIGGER zz_kv_full`)
	e.s.st.DB.Exec(`DROP TRIGGER zz_dict_full`)
	rec = form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape("SAID MORE"), "came", url.QueryEscape("SAID"), "save_id", "s1")
	d, _, _ = e.s.st.GetDictation(id)
	t.Logf("resent: %d; text %q", rec.Code, d.Text)
}

// Guard (Unset): a save whose apply failed once is kept when sent again.
func TestASaveThatFailedOnceIsKeptWhenSentAgain(t *testing.T) {
	e := ideasEnv(t, "")
	id := "dict-zz15uns1"
	if err := e.s.st.AddDictation(store.Dictation{ID: id, Source: "voice", Status: store.DictDraft, Text: "SAID"}); err != nil {
		t.Fatal(err)
	}
	e.s.st.DB.Exec(`CREATE TRIGGER zz_dict_full BEFORE UPDATE ON dictations BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`)
	rec := form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape("SAID MORE"), "came", url.QueryEscape("SAID"), "save_id", "s1")
	e.s.st.DB.Exec(`DROP TRIGGER zz_dict_full`)
	rec2 := form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape("SAID MORE"), "came", url.QueryEscape("SAID"), "save_id", "s1")
	d, _, _ := e.s.st.GetDictation(id)
	t.Logf("%d then %d: %q", rec.Code, rec2.Code, d.Text)
	if !strings.Contains(d.Text, "MORE") {
		t.Errorf("sent again after a failure: not kept")
	}
}

// Guard (prune): a fresh save record survives the daily prune; an old one goes.
func TestPruningKeepsFreshSaveRecords(t *testing.T) {
	e := ideasEnv(t, "")
	st := e.s.st
	st.Set(savedKey+"d1:fresh", strconv.FormatInt(time.Now().Unix(), 10))
	st.Set(savedKey+"d1:old", strconv.FormatInt(time.Now().Add(-31*24*time.Hour).Unix(), 10))
	e.s.pruneAudio()
	if st.Get(savedKey+"d1:fresh") == "" || st.Get(savedKey+"d1:old") != "" {
		t.Errorf("fresh %q old %q", st.Get(savedKey+"d1:fresh"), st.Get(savedKey+"d1:old"))
	}
}

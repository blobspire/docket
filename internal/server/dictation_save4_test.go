package server

// Review round 15: each test failed before its fix, or covers a rule no
// other test did.

import (
	"net/url"
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/store"
)

// Z7: the claim of a save's key fails (a write error on kv). Is the save reported
// kept while it wasn't?
func TestAClaimThatFailsIsntKept(t *testing.T) {
	e := ideasEnv(t, "")
	id := "dict-claim0001"
	if err := e.s.st.AddDictation(store.Dictation{ID: id, Source: "voice", Status: store.DictDraft, Text: "SAID"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.st.DB.Exec(`CREATE TRIGGER zz BEFORE INSERT ON kv WHEN NEW.k LIKE 'dict:saved:%' BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	r := form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape("SAID MORE"), "came", url.QueryEscape("SAID"), "save_id", "s1")
	d, _, _ := e.s.st.GetDictation(id)
	t.Logf("%d %s; text %q", r.Code, r.Body.String(), d.Text)
	if r.Code < 300 && !strings.Contains(d.Text, "MORE") {
		t.Errorf("SILENT: answered %d (kept), but it wasn't: %q", r.Code, d.Text)
	}
}

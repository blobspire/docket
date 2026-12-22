package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/store"
)

// P5 (server): a save lands while the transcriber is mid-way (it read the
// dictation before the save): the save survives the transcriber's write.
func TestPageSavedWhileItsTranscribed(t *testing.T) {
	gate, in := make(chan struct{}), make(chan struct{}, 1)
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in <- struct{}{}
		<-gate
		w.Write([]byte(`{"text":"SAID"}`))
	}))
	defer ws.Close()
	e := newEnv(t, "person = \"Cole\"\n[transcribe]\nurl = \""+ws.URL+"/inference\"\n")
	id := "dict-zz9psave1"
	os.MkdirAll(filepath.Dir(e.s.blobPath("abc")), 0o755)
	os.WriteFile(e.s.blobPath("abc"), []byte("RIFF"), 0o644)
	if err := e.s.st.AddDictation(store.Dictation{ID: id, Source: "voice", Status: store.DictTranscribing, Text: "typed", AudioSHA: "abc"}); err != nil {
		t.Fatal(err)
	}
	d, _, _ := e.s.st.GetDictation(id)
	done := make(chan struct{})
	go func() { e.s.transcribeOne(e.ctx, d); close(done) }()
	<-in
	rec := form(e, "/dictation/"+id+"/do/save", "text", url.QueryEscape("typed MORE"), "came", "typed")
	close(gate)
	<-done
	d, _, _ = e.s.st.GetDictation(id)
	t.Logf("save %d %s; now %s %q", rec.Code, rec.Body, d.Status, d.Text)
	if d.Text != "typed MORE\n\nSAID" {
		t.Errorf("got %q", d.Text)
	}
}

// checked; nothing heard (no audio), typed before and more after
// tapping stop: the server sends what was typed at once. Is what was added
// after the tap sent, or kept?
func TestPageNothingHeardKeepsWhatsAddedAfterTheTap(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(nothingHeard)
	b.js(`window.finHeld = true`)
	b.record(true)
	b.js(popText + `.focus()`)
	b.typeText("first")
	b.click("#ds-rec")
	b.until("it waits to finish", `window.waits`)
	b.typeText(" and more")
	b.js(`window.finHeld = false`)
	time.Sleep(3 * time.Second)
	t.Logf("page: %s", b.js(z7State))
	got := askedSoon(t, e, 1)
	t.Logf("asked %q dicts %v", got, z7Dicts(t, e))
	// What was typed when you tapped went; what you added since stays to send.
	if len(got) != 1 || got[0] != "first" || !strings.Contains(b.js(popText+`.value`), "and more") || strings.Contains(b.js(popTitle), "closed") {
		t.Errorf("asked %q; the page: %s", got, b.js(z7State))
	}
	_ = url.QueryEscape
}

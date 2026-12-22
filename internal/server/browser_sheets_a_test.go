package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/store"
)

// Typed while its words were being made out, then the words came, then closed.
func TestPageWhatYouTypeWhileItTranscribesIsKept(t *testing.T) {
	for _, more := range []string{"", " AND MORE"} {
		t.Run("more="+strings.TrimSpace(more), func(t *testing.T) {
			e, b := z7Dictating(t, z7Words)
			b.js(`window.wordsHeld = true`)
			b.record(true)
			b.click("#ds-rec")
			b.js(popText + `.focus()`)
			b.typeText("but keep run 7")
			b.until("its words are ready", `window.waits`)
			b.js(`window.wordsHeld = false`)
			b.until("its words are here", popText+`.value === "DELETE THE OLD RUNS\n\nbut keep run 7"`)
			if more != "" {
				b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
				b.typeText(more)
			}
			b.key("Escape")
			b.until("it says it's kept", `document.body.innerText.includes("Saved as a draft")`)
			time.Sleep(1500 * time.Millisecond)
			t.Logf("page: %s", b.js(z7State))
			ds := waitDicts(t, e, 1)
			if !strings.Contains(ds[0].Text, "but keep run 7") {
				t.Errorf("the draft is %s %q", ds[0].Status, ds[0].Text)
			}
		})
	}
}

// Closed with words added before the upload had finished.
func TestPageClosedBeforeTheUploadEnds(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(`window.finHeld = true`)
	b.record(true)
	b.click("#ds-rec")
	b.until("it waits to finish", `window.waits`)
	b.js(`{ const x = ` + popText + `; x.focus(); }`)
	b.typeText("BUT KEEP RUN 7")
	b.key("Escape")
	time.Sleep(1500 * time.Millisecond)
	b.js(`window.finHeld = false`)
	time.Sleep(1500 * time.Millisecond)
	t.Logf("page: %s; reqs %s", b.js(z7State), b.js(`window.reqs.join(" ")`))
	ds := waitDicts(t, e, 1)
	if !strings.Contains(ds[0].Text, "BUT KEEP RUN 7") {
		t.Errorf("the draft is %s %q", ds[0].Status, ds[0].Text)
	}
}

// Transcribing failed for real: what you type in its place is sent.
func TestPageTypedAfterTranscribingFailed(t *testing.T) {
	e, b := z7Dictating(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 500) })
	b.record(true)
	b.click("#ds-rec")
	b.until("it failed", `document.querySelector("#ds-msg").classList.contains("bad")`)
	t.Logf("failed: %s; %v", b.js(z7State), z7Dicts(t, e))
	b.js(popText + `.focus()`)
	b.typeText("Typed instead")
	b.click("#ds-send")
	time.Sleep(1500 * time.Millisecond)
	t.Logf("after Send: %s; %v", b.js(z7State), z7Dicts(t, e))
	b.click("#ds-rec")
	time.Sleep(800 * time.Millisecond)
	t.Logf("after mic: %s", b.js(z7State))
	if got := asked(t, e); len(got) != 1 {
		t.Errorf("asked %q", got)
	}
	_ = store.DictFailed
}

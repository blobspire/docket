package server

import (
	"testing"
)

// What was typed before stopping is changed while it transcribes; the
// words come; closed with nothing more changed.
func TestPageWhatYouChangeWhileItTranscribesIsKept(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(`window.wordsHeld = true`)
	b.record(true)
	b.js(popText + `.focus()`)
	b.typeText("Look at run 1")
	b.click("#ds-rec")
	b.until("its words are ready", `window.waits`)
	b.js(popText + `.value = "Check run 1"; window.wordsHeld = false`)
	b.until("they're here", popText+`.value.includes("DELETE")`)
	t.Logf("box: %q", b.js(popText+`.value`))
	b.key("Escape")
	b.until("it says it's kept", `document.body.innerText.includes("Saved as a draft")`)
	ds := waitDicts(t, e, 1)
	if ds[0].Text != "Check run 1\n\nDELETE THE OLD RUNS" {
		t.Errorf("the draft is %q", ds[0].Text)
	}
}

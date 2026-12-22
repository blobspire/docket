package server

import (
	"strings"
	"testing"
	"time"
)

// checked; nothing heard; "first" typed before the tap, then fixed to
// "First (fixed)" and more added after it. The server sends "first" as it
// was. The box says what went, and keeps your changes for you to send.
func TestPageNothingHeardAfterAFix(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(nothingHeard)
	b.js(`window.finHeld = true`)
	b.record(true)
	b.js(popText + `.focus()`)
	b.typeText("first")
	b.click("#ds-rec")
	b.until("it waits to finish", `window.waits`)
	b.js(popText + `.value = "First (fixed) and more"; 1`)
	b.js(`window.finHeld = false`)
	time.Sleep(3 * time.Second)
	t.Logf("page: %s", b.js(z7State))
	// What went is said, and your changes are left for you to send or not.
	got := askedSoon(t, e, 1)
	if len(got) != 1 || got[0] != "first" || b.js(popText+`.value`) != "First (fixed) and more" || !strings.Contains(b.js(`document.querySelector("#ds-msg").textContent`), `"first"`) {
		t.Errorf("asked %q; the page: %s", got, b.js(z7State))
	}
}

// Review round 13: what went is taken off what you typed only at a word's
// end: "first" changed to "firstly more" stays as it is.
func TestPageNothingHeardAfterAChangedWord(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(nothingHeard)
	b.js(`window.finHeld = true`)
	b.record(true)
	b.js(popText + `.focus()`)
	b.typeText("first")
	b.click("#ds-rec")
	b.until("it waits to finish", `window.waits`)
	b.js(popText + `.value = "firstly more"; 1`)
	b.js(`window.finHeld = false`)
	time.Sleep(3 * time.Second)
	if got := askedSoon(t, e, 1); len(got) != 1 || got[0] != "first" || b.js(popText+`.value`) != "firstly more" {
		t.Errorf("asked %q; the page: %s", got, b.js(z7State))
	}
}

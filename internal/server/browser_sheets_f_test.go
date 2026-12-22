package server

import (
	"strings"
	"testing"
	"time"
)

// typed question sending; closed, reopened (box still says it), mic
// tapped; the send lands; then the recording is stopped (or checked+sent).
// How many times is the typed question asked?
func TestPageAReopenedRecordingDoesntAskAgain(t *testing.T) {
	for _, check := range []bool{false, true} {
		t.Run(map[bool]string{false: "send-when-stop", true: "check"}[check], func(t *testing.T) {
			e, b := z7Dictating(t, z7Words)
			b.slowly("/act", 1500)
			b.popUp()
			b.typeText("Is it ok?")
			b.click("#ds-send")
			b.until("it's on its way", `window.came`)
			b.key("Escape")
			b.popUp()
			b.js(`{ const auto = document.querySelector("#ds-auto"); if (auto.checked === ` + map[bool]string{false: "false", true: "true"}[check] + `) auto.click(); }`)
			b.click("#ds-rec")
			b.until("it records", recording)
			b.until("the send landed", `window.said.some((s) => s.startsWith("Asked"))`)
			t.Logf("landed: %s", b.js(z7State))
			time.Sleep(500 * time.Millisecond)
			b.click("#ds-rec")
			if check {
				b.until("its words", popText+`.value.includes("DELETE")`)
				t.Logf("box to check: %s", b.js(z7State))
				b.click("#ds-send")
			}
			b.until("closed", popTitle+`.includes("closed")`)
			got := askedSoon(t, e, 2)
			n := 0
			for _, g := range got {
				n += strings.Count(g, "Is it ok?")
			}
			t.Logf("asked %q", got)
			if n != 1 {
				t.Errorf("DUP: 'Is it ok?' asked %d times: %q", n, got)
			}
		})
	}
}

// Send when I stop; slow storage; typed once the stopped recording is
// being kept (its last storage write), before the pop-up closes itself.
func TestPageTypedWhileItsLastKeptGoesWithIt(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.record(false)
	b.slowStorage(1200)
	b.js(keepingHeld)
	b.js(popText + `.focus()`)
	b.typeText("first")
	b.click("#ds-rec")
	b.until("it's being kept", `window.keeping`)
	b.typeText(" and second")
	t.Logf("typed: %s", b.js(z7State))
	b.until("it's sent", popTitle+`.includes("closed")`)
	got := askedSoon(t, e, 1)
	t.Logf("asked %q said %s", got, b.js(`window.said.join(" | ")`))
	if len(got) != 1 || !strings.Contains(got[0], "second") {
		t.Errorf("LOST: asked %q", got)
	}
}

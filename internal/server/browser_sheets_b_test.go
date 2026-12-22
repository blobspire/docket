package server

import (
	"strings"
	"testing"
	"time"
)

// A typed question still being sent; closed, reopened (it still says it),
// and the microphone tapped there before the send lands.
func TestPageASendLandingLeavesAReopenedRecordingAlone(t *testing.T) {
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
			t.Logf("reopened: %s", b.js(z7State))
			b.js(`{ const auto = document.querySelector("#ds-auto"); if (auto.checked === ` + map[bool]string{false: "false", true: "true"}[check] + `) auto.click(); }`)
			b.click("#ds-rec")
			b.until("it records", recording)
			time.Sleep(4000 * time.Millisecond)
			t.Logf("after: %s; dicts %v", b.js(z7State), z7Dicts(t, e))
			got := askedSoon(t, e, 2)
			t.Logf("asked %q", got)
			n := 0
			for _, g := range got {
				n += strings.Count(g, "Is it ok?")
			}
			if n != 1 {
				t.Errorf("'Is it ok?' asked %d times: %q; dicts %v", n, got, z7Dicts(t, e))
			}
		})
	}
}

// Paused, resumed, paused again, then sent: one dictation, all of it.
func TestPagePauseResumePauseSend(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.record(false)
	time.Sleep(3500 * time.Millisecond) // past one chunk
	b.js(`window.locked = true`)
	b.until("it's paused", `document.querySelector("#ds-msg").textContent.startsWith("Paused")`)
	b.js(`window.locked = false`)
	b.click("#ds-rec")
	b.until("it records again", recording)
	time.Sleep(3500 * time.Millisecond)
	b.js(`window.locked = true`)
	b.until("it's paused again", `document.querySelector("#ds-msg").textContent.startsWith("Paused")`)
	b.js(`window.locked = false`)
	b.click("#ds-send")
	b.until("it's sent", popTitle+`.includes("closed")`)
	got := askedSoon(t, e, 1)
	ds, _ := e.s.st.RecentDictations(0)
	for _, d := range ds {
		t.Logf("dict %s %s ms=%d next=%d", d.ID, d.Status, d.AudioMS, d.NextSeq)
	}
	if len(got) != 1 || len(ds) != 1 {
		t.Errorf("asked %q, %d dictations", got, len(ds))
	}
}

// Paused, tap to resume with a slow microphone, Send while it opens.
func TestPageResumedOnASlowMicrophone(t *testing.T) {
	for _, how := range []string{"send", "close"} {
		t.Run(how, func(t *testing.T) {
			e, b := z7Dictating(t, z7Words)
			b.record(false)
			b.js(`window.locked = true`)
			b.until("it's paused", `document.querySelector("#ds-msg").textContent.startsWith("Paused")`)
			b.js(`window.locked = false; window.micHeld = true`)
			b.click("#ds-rec")
			b.until("it's opening", `window.waits`)
			if how == "send" {
				b.click("#ds-send")
			} else {
				b.key("Escape")
			}
			time.Sleep(800 * time.Millisecond)
			b.js(`window.micHeld = false`)
			time.Sleep(1500 * time.Millisecond)
			t.Logf("page: %s", b.js(z7State))
			if b.js(`String(window.mics)`) != "0" || b.js(recording) == "true" {
				t.Errorf("mic left on: %s", b.js(z7State))
			}
			got := askedSoon(t, e, 1)
			if ds, _ := e.s.st.RecentDictations(0); len(got) != 1 || len(ds) != 1 {
				t.Errorf("asked %q; dicts %v", got, z7Dicts(t, e))
			}
		})
	}
}

// Send when I stop on; typed more while it stops on slow storage.
func TestPageTypedWhileItStopsGoesWithIt(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.record(false)
	b.slowStorage(800)
	b.js(popText + `.focus()`)
	b.typeText("first")
	b.click("#ds-rec")
	b.typeText(" and second")
	b.until("it's sent", popTitle+`.includes("closed")`)
	got := askedSoon(t, e, 1)
	if len(got) != 1 || !strings.Contains(got[0], "second") {
		t.Errorf("asked %q", got)
	}
}

// The same, closed before it has stopped: what was typed still goes with it.
func TestPageTypedWhileItStopsThenClosedGoesWithIt(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.record(false)
	b.slowStorage(800)
	b.js(popText + `.focus()`)
	b.typeText("first")
	b.click("#ds-rec")
	b.typeText(" and second")
	b.js(closePop)
	b.until("closed", popTitle+`.includes("closed")`)
	got := askedSoon(t, e, 1)
	if len(got) != 1 || !strings.Contains(got[0], "second") {
		t.Errorf("asked %q", got)
	}
}

// keepingHeld marks the moment a stopped recording is being kept, and holds
// that (and every storage write) back a while.
const keepingHeld = `{ const put = IDBObjectStore.prototype.put; IDBObjectStore.prototype.put = function (v, ...a) { if (this.name === "dicts" && v && v.done) window.keeping = true; return put.call(this, v, ...a); }; } 1`

// Check it first: what's typed once you've tapped goes after its words, as
// what's typed while they're made out does.
func TestPageTypedWhileItStopsGoesAfterItsWords(t *testing.T) {
	_, b := dictating(t)
	b.record(true)
	b.slowStorage(600)
	b.js(keepingHeld)
	b.js(popText + `.focus()`)
	b.click("#ds-rec")
	b.typeText("but keep run 7")
	if b.js(`String(!!window.keeping)`) != "false" {
		t.Fatal("typed too late to tell")
	}
	b.until("its words are here", popText+`.value === "DELETE THE OLD RUNS\n\nbut keep run 7"`)
}

// Closed while it's being kept: what was typed by then goes with it.
func TestPageClosedWhileItsBeingKept(t *testing.T) {
	e, b := dictating(t)
	b.record(true)
	b.slowStorage(600)
	b.js(keepingHeld)
	b.js(popText + `.focus()`)
	b.typeText("first")
	b.click("#ds-rec")
	b.until("it's being kept", `window.keeping`)
	b.typeText(" and more")
	b.js(closePop)
	ds := waitDicts(t, e, 1)
	if len(ds) != 1 || !strings.Contains(ds[0].Text, "first and more") {
		t.Fatalf("kept %+v", ds)
	}
}

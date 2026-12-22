package server

import (
	"strings"
	"testing"
	"time"
)

// makeLeftOld: the stored recordings look abandoned, so the next load sends them.
const makeLeftOld = `new Promise((ok) => { const r = indexedDB.open("docket-dictation", 1); r.onsuccess = () => { const t = r.result.transaction("dicts", "readwrite"), s = t.objectStore("dicts"), g = s.getAll(); g.onsuccess = () => { for (const d of g.result) { d.beat = 1; d.created = 1; s.put(d); } }; t.oncomplete = () => ok(JSON.stringify(g.result.map((d) => [d.id, d.text, d.done, d.auto]))); }; })`

// checked recording, its upload held; words added; closed ("Saved as a
// draft"); then the page reloads (or you go to another page) before the
// upload ends. The recording reaches docket on a later load: with what you added?
func TestPageAddedThenReloadedIsKept(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(`window.finHeld = true`)
	b.record(true)
	b.js(popText + `.focus()`)
	b.typeText("first")
	b.click("#ds-rec")
	b.until("it waits to finish", `window.waits`)
	b.typeText(" BUT KEEP RUN 7")
	b.key("Escape")
	b.until("it says it's kept", `window.said.some((s) => s.includes("Saved as a draft"))`)
	t.Logf("closed: %s", b.js(z7State))
	b.call("Page.reload", map[string]any{})
	time.Sleep(1500 * time.Millisecond)
	b.until("loaded", `document.readyState === "complete" && window.docketDictate`)
	t.Logf("stored: %s", b.js(`(`+makeLeftOld+`)`))
	b.call("Page.reload", map[string]any{})
	time.Sleep(1500 * time.Millisecond)
	b.until("loaded", `document.readyState === "complete" && window.docketDictate`)
	ds := waitDicts(t, e, 1)
	t.Logf("dicts %v", z7Dicts(t, e))
	if !strings.Contains(ds[0].Text, "BUT KEEP RUN 7") {
		t.Errorf("LOST additions: the draft is %s %q (it said %q)", ds[0].Status, ds[0].Text, "Saved as a draft")
	}
}

// stopping on slow storage, typed more, closed, then opened for another
// item and typed there before it has been kept: each goes where it belongs.
func TestPageStoppingThenAnotherItem(t *testing.T) {
	for _, check := range []bool{false, true} {
		t.Run(map[bool]string{false: "send-when-stop", true: "check"}[check], func(t *testing.T) {
			e, b := z7Dictating(t, z7Words)
			b.record(check)
			b.slowStorage(900)
			b.js(keepingHeld)
			b.js(popText + `.focus()`)
			b.typeText("first")
			b.click("#ds-rec")
			b.typeText(" X1")
			b.js(closePop)
			b.js(another)
			b.js(popText + `.focus()`)
			b.typeText("Y2 for the other")
			b.until("it's being kept", `window.keeping`)
			time.Sleep(3 * time.Second)
			t.Logf("page: %s", b.js(z7State))
			t.Logf("dicts %v", z7Dicts(t, e))
			ds := waitDicts(t, e, 1)
			for _, d := range ds {
				if strings.Contains(d.Text, "Y2") || d.AskItem != "dk-brow0001" || !strings.Contains(d.Text, "X1") {
					t.Errorf("MISDIRECTED: %+v", d)
				}
			}
			other, _ := e.s.st.TalkOn("dk-brow0002")
			if len(other) != 0 {
				t.Errorf("asked about the other: %+v", other)
			}
			if b.js(popText+`.value`) != "Y2 for the other" {
				t.Errorf("the other box: %q", b.js(popText+`.value`))
			}
		})
	}
}

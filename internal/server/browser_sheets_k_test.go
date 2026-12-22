package server

import (
	"strings"
	"testing"
	"time"
)

const keptDicts = `new Promise((ok) => { const r = indexedDB.open("docket-dictation", 1); r.onsuccess = () => { const g = r.result.transaction("dicts", "readonly").objectStore("dicts").getAll(); g.onsuccess = () => ok(JSON.stringify(g.result.map((d) => [d.id, d.text, d.done, d.auto, d.save]))); }; })`

// checked recording; closed with words added just as its upload ends
// (while the upload drops its stored record): the record isn't put back,
// so a later load sends nothing again.
func TestPageClosedAsTheUploadEnds(t *testing.T) {
	for _, edit := range []bool{false, true} {
		t.Run(map[bool]string{false: "appended", true: "edited"}[edit], func(t *testing.T) {
			e, b := z7Dictating(t, z7Words)
			b.record(true)
			b.js(popText + `.focus()`)
			b.typeText("first")
			// Only dropping a stored recording is slow (1.5 s).
			b.js(`Object.defineProperty(IDBTransaction.prototype, "oncomplete", { configurable: true, set(f) { this.addEventListener("complete", (e) => setTimeout(() => f(e), this.slowDrop ? 1500 : 0)); } }); { const del = IDBObjectStore.prototype.delete; IDBObjectStore.prototype.delete = function (k) { if (this.name === "dicts") { window.dropping = true; this.transaction.slowDrop = true; } return del.call(this, k); }; } 1`)
			b.click("#ds-rec")
			b.until("its upload drops its record", `window.dropping`)
			if edit {
				b.js(popText + `.value = "FIRST CHANGED plus MORE"; 1`)
			} else {
				b.typeText(" plus MORE")
			}
			b.key("Escape")
			time.Sleep(5 * time.Second)
			t.Logf("closed: %s", b.js(z7State))
			t.Logf("left in IndexedDB: %s", b.js(`(`+keptDicts+`)`))
			t.Logf("server: %v", z7Dicts(t, e))
			b.call("Page.reload", map[string]any{})
			time.Sleep(1500 * time.Millisecond)
			b.until("loaded", `document.readyState === "complete" && window.docketDictate`)
			t.Logf("stored: %s", b.js(`(`+makeLeftOld+`)`))
			b.call("Page.reload", map[string]any{})
			time.Sleep(1500 * time.Millisecond)
			b.until("loaded", `document.readyState === "complete" && window.docketDictate`)
			time.Sleep(4 * time.Second)
			got := asked(t, e)
			ds := z7Dicts(t, e)
			t.Logf("after the later load: dicts %v asked %q", ds, got)
			if len(ds) != 1 {
				t.Errorf("EXTRA dictation: %v", ds)
			}
			if len(got) != 0 {
				t.Errorf("SENT unasked: %q", got)
			}
			if n := strings.Count(strings.Join(ds, " "), "MORE"); n != 1 {
				t.Errorf("MORE appears %d times: %v", n, ds)
			}
		})
	}
}

// checked recording, upload held; words added; closed. The upload ends
// but its save can't reach docket (network error): you're told.
func TestPageASaveThatCantReachDocketSaysSo(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(`window.finHeld = true`)
	b.record(true)
	b.js(popText + `.focus()`)
	b.typeText("first")
	b.click("#ds-rec")
	b.until("it waits to finish", `window.waits`)
	b.typeText(" BUT KEEP THIS")
	b.key("Escape")
	b.until("it says it's kept", `window.said.some((s) => s.includes("Saved as a draft"))`)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/do/save") ? Promise.reject(new TypeError("Failed to fetch")) : f(u, o); } 1`)
	b.js(`window.finHeld = false`)
	time.Sleep(12 * time.Second) // (it tries a few times)
	b.until("it's told it wasn't kept", `window.said.some((s) => s.includes("wasn't kept"))`)
	ds := waitDicts(t, e, 1)
	said := b.js(`window.said.join(" | ")`)
	t.Logf("dicts %v; toasts %s; left: %s; ls: %s", z7Dicts(t, e), said, b.js(`(`+keptDicts+`)`), b.js(`JSON.stringify(Object.keys(localStorage))`))
	if !strings.Contains(ds[0].Text, "BUT KEEP THIS") && !strings.Contains(said, "wasn't kept") {
		t.Errorf("SILENTLY LOST: the draft is %q and nothing said so (%s)", ds[0].Text, said)
	}
}

// The same, but docket can't be reached only once: it's tried again, and
// what you added is kept.
func TestPageASaveThatFailsOnceIsTriedAgain(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(`window.finHeld = true`)
	b.record(true)
	b.js(popText + `.focus()`)
	b.typeText("first")
	b.click("#ds-rec")
	b.until("it waits to finish", `window.waits`)
	b.typeText(" BUT KEEP THIS")
	b.key("Escape")
	b.until("it says it's kept", `window.said.some((s) => s.includes("Saved as a draft"))`)
	b.js(`{ const f = window.fetch; let once = true; window.fetch = (u, o) => String(u).includes("/do/save") && once ? (once = false, Promise.reject(new TypeError("Failed to fetch"))) : f(u, o); } 1`)
	b.js(`window.finHeld = false`)
	time.Sleep(4 * time.Second)
	ds := waitDicts(t, e, 1)
	if said := b.js(`window.said.join(" | ")`); !strings.Contains(ds[0].Text, "BUT KEEP THIS") || strings.Contains(said, "wasn't kept") {
		t.Errorf("the draft is %q (%s)", ds[0].Text, said)
	}
}

// Review round 13: an addition saved while transcribing whose answer never
// came back (the page went away then): the next load sends it again, after
// the words came, and it's kept once.
func TestPageASaveSentAgainByTheNextLoad(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(`window.finHeld = true`)
	b.record(true)
	b.js(popText + `.focus()`)
	b.typeText("first")
	b.click("#ds-rec")
	b.until("it waits to finish", `window.waits`)
	b.typeText(" BUT KEEP THIS")
	b.key("Escape")
	b.until("it says it's kept", `window.said.some((s) => s.includes("Saved as a draft"))`)
	// The save reaches docket; its answer never comes back.
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/do/save") ? f(u, o).then(() => { window.saved = true; return new Promise(() => {}); }) : f(u, o); } 1`)
	b.js(`window.finHeld = false`)
	b.until("saved", `window.saved`)
	time.Sleep(2 * time.Second)
	t.Logf("after the save: %v; left %s", z7Dicts(t, e), b.js(`(`+keptDicts+`)`))
	b.call("Page.reload", map[string]any{})
	time.Sleep(1500 * time.Millisecond)
	b.until("loaded", `document.readyState === "complete" && window.docketDictate`)
	t.Logf("stored: %s", b.js(`(`+makeLeftOld+`)`))
	b.call("Page.reload", map[string]any{})
	time.Sleep(1500 * time.Millisecond)
	b.until("loaded", `document.readyState === "complete" && window.docketDictate`)
	time.Sleep(5 * time.Second)
	ds := z7Dicts(t, e)
	t.Logf("after the next load: %v", ds)
	if n := strings.Count(strings.Join(ds, " "), "BUT KEEP THIS"); n != 1 || len(ds) != 1 {
		t.Errorf("DUP: %v", ds)
	}
}

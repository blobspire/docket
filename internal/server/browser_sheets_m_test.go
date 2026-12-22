package server

import (
	"strings"
	"testing"
	"time"
)

// Review round 14, P1: question A fails slowly. Meanwhile you reopen, ask B (lands fast, the
// pop-up closes), and open the pop-up again for the same item. A then fails:
// the pop-up is open for its item, idle. Is A anywhere after you close it?
func TestPageAFailedQuestionAfterASecondLanded(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`{ const f = window.fetch; let n = 0; window.fetch = (u, o) => { if (String(u).includes("/act") && n++ === 0) return new Promise((ok) => setTimeout(() => ok(new Response(JSON.stringify({ error: "nope" }), { status: 500 })), 5000)); return f(u, o); }; } 1`)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	b.popUp()
	b.typeText("Question B")
	b.click("#ds-send")
	b.until("B landed, closed", popTitle+`.includes("closed")`)
	b.popUp()
	t.Logf("reopened while A is on its way: %s", b.js(z7State))
	if m := b.js(`document.querySelector("#ds-msg").textContent`); !strings.Contains(m, "on its way") {
		t.Errorf("reopened while A is on its way, it says %q", m)
	}
	time.Sleep(5500 * time.Millisecond) // A fails
	t.Logf("after A failed: %s", b.js(z7State))
	b.key("Escape")
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("opened again: %s", b.js(z7State))
	if !strings.Contains(box, "Question A") {
		t.Errorf("LOST: question A is nowhere (told it's kept); the box says %q", box)
	}
}

// Review round 14, P2: question A fails while B, asked in the reopened pop-up, is still being
// sent (the box is read-only); then B fails too. You close. Is A anywhere?
func TestPageTwoFailedQuestions(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`{ const f = window.fetch; let n = 0; window.fetch = (u, o) => { if (String(u).includes("/act")) { const ms = n++ === 0 ? 3000 : 6000; return new Promise((ok) => setTimeout(() => ok(new Response(JSON.stringify({ error: "nope" }), { status: 500 })), ms)); } return f(u, o); }; } 1`)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	b.popUp()
	b.typeText("Question B")
	b.click("#ds-send")
	time.Sleep(3500 * time.Millisecond) // A fails
	t.Logf("after A failed: %s", b.js(z7State))
	b.until("B failed", `document.querySelector("#ds-err").textContent !== ""`)
	t.Logf("after both failed: %s", b.js(z7State))
	// Both are in the box at once, A first.
	if v := b.js(popText + `.value`); v != "Question A\n\nQuestion B" {
		t.Errorf("after both failed, the box says %q", v)
	}
	b.key("Escape")
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("opened again: %s", b.js(z7State))
	if !strings.Contains(box, "Question A") || !strings.Contains(box, "Question B") {
		t.Errorf("LOST: the box says %q", box)
	}
}

// Review round 14, P3: the Ideas card drawn before the pop-up's save lands; you fix a word on
// the card and Send. Is what you added in the pop-up sent?
func TestPageAnEditedIdeasCardBeforeTheSaveLands(t *testing.T) {
	e, b := z6Ideas(t)
	time.Sleep(1500 * time.Millisecond)
	b.call("Page.navigate", map[string]any{"url": b.url + "/ideas"})
	b.until("ideas loads", `location.pathname === "/ideas" && document.readyState === "complete" && window.docketDictate`)
	b.js(`document.querySelector("button.nw[data-dictate]").click()`)
	b.until("open", `!document.querySelector("#dscrim").hidden`)
	b.js(`{ const auto = document.querySelector("#ds-auto"); if (auto.checked) auto.click(); }`)
	b.click("#ds-rec")
	b.until("it records", z6Rec)
	time.Sleep(700 * time.Millisecond)
	b.click("#ds-rec")
	b.until("words", popText+`.value === "SPOKEN WORDS"`)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/do/save") ? new Promise((ok) => setTimeout(() => ok(f(u, o)), 4000)) : f(u, o); } 1`)
	b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
	b.typeText(" MORE")
	b.key("Escape")
	b.until("the card, drawn before the save lands", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.value = "SPOKEN WORDZ"; x.dispatchEvent(new Event("input", { bubbles: true })); } 1`)
	b.js(`document.querySelector("form.ia-d button.pri").click()`)
	time.Sleep(6 * time.Second)
	ds := z6Dicts(t, e)
	t.Logf("dicts %v; toasts %s", ds, b.js(`String(document.querySelector("#toast-t")?.textContent)`))
	// Neither replaces the other unseen: it isn't sent, and you're told.
	if !z6Has(ds, "MORE") || !strings.Contains(b.js(`String(document.querySelector("#toast-t")?.textContent)`), "in this card now") {
		t.Errorf("LOST the pop-up's addition, or not told: %v", ds)
	}
}

// Review round 14, P4: question A fails while you check a recording in the reopened pop-up
// (it's kept as the item's draft, with a toast); the recording turns out
// empty, so the check ends with the pop-up still open; you close it.
func TestPageAFailedQuestionDuringACheckThatEnds(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/act") ? new Promise((ok) => setTimeout(() => ok(new Response(JSON.stringify({ error: "nope" }), { status: 500 })), 3000)) : f(u, o); } 1`)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	b.popUp()
	b.js(nothingHeard)
	b.js(`window.finHeld = true`)
	b.js(`{ const auto = document.querySelector("#ds-auto"); if (auto.checked) auto.click(); }`)
	b.click("#ds-rec")
	b.until("it records", recording)
	time.Sleep(500 * time.Millisecond)
	b.click("#ds-rec")
	b.until("it waits to finish", `window.waits`)
	time.Sleep(3500 * time.Millisecond) // A fails
	t.Logf("after A failed: %s", b.js(z7State))
	b.js(`window.finHeld = false`)
	time.Sleep(3 * time.Second)
	t.Logf("the check ended: %s", b.js(z7State))
	b.key("Escape")
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("opened again: %s", b.js(z7State))
	if !strings.Contains(box, "Question A") {
		t.Errorf("LOST: question A is nowhere (told it's kept); the box says %q", box)
	}
}

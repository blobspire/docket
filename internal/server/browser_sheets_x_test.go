package server

// Review round 19: each test failed before its fix, or covers a rule no
// other test did.

import (
	"strings"
	"testing"
	"time"
)

// Holds every /act POST until released: release(i, true) sends it on, release(i, false) fails it with a 500.
const z19Hold = `{ const f = window.fetch; window.held = []; window.fetch = (u, o) => String(u).includes("/act") ? new Promise((ok) => window.held.push({ u, o, ok, f })) : f(u, o);
  window.release = (i, pass) => { const h = window.held[i]; if (pass) h.f(h.u, h.o).then(h.ok); else h.ok(new Response(JSON.stringify({ error: "nope" }), { status: 500 })); }; } 1`

// P1: Q1 on its way, closed, reopened; Q2 (which starts with Q1's words) sent, closed while sending.
// Before c27a68e, closing a box that's sending wrote nothing (boxWas was the box).
func TestPageAQuestionStartingWithAnotherLeavesNoFragment(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(z19Hold)
	b.popUp()
	b.typeText("Check the logs")
	b.click("#ds-send")
	b.until("Q1 held", `window.held.length === 1`)
	b.key("Escape")
	time.Sleep(300 * time.Millisecond)
	b.popUp()
	t.Logf("reopened: %s", b.js(z7State))
	b.typeText("Check the logs again please")
	b.click("#ds-send")
	b.until("Q2 held", `window.held.length === 2`)
	b.key("Escape")
	time.Sleep(300 * time.Millisecond)
	t.Logf("drafts while both on their way: %s", b.js(`localStorage.getItem("docket-drafts")`))
	b.js(`window.release(0, true); window.release(1, true); 1`)
	time.Sleep(1500 * time.Millisecond)
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("after both asked: %s; drafts %s", b.js(z7State), b.js(`localStorage.getItem("docket-drafts")`))
	if box != "" {
		t.Errorf("both questions were asked, yet the box opens with %q", box)
	}
}

// P2: a stored returned entry that is a list holding a null (JSON of [undefined]).
func TestPageAReturnedListWithANull(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`localStorage.setItem("docket-returned", JSON.stringify({ "dk-brow0001": [null] })); 1`)
	b.js(r16Fail)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	time.Sleep(2 * time.Second)
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("%s; returned %s; drafts %s", b.js(z7State), b.js(`localStorage.getItem("docket-returned")`), b.js(`localStorage.getItem("docket-drafts")`))
	if !strings.Contains(box, "Question A") {
		t.Errorf("LOST with [null] in returned: box %q", box)
	}
}

// P3: send fails with the box open (kept as draft at once); then the user records (auto off,
// to check), the words come, they send the review. Does the typed draft come back after?
func TestPageAFailedQuestionThenARecordingSent(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(r16Fail)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	time.Sleep(2500 * time.Millisecond)
	t.Logf("after fail: %s; drafts %s", b.js(z7State), b.js(`localStorage.getItem("docket-drafts")`))
	b.record(true)
	b.click("#ds-rec")
	b.until("words to check", popText+`.value.includes("DELETE THE OLD RUNS") && !`+popText+`.readOnly`)
	t.Logf("checking: %s", b.js(z7State))
	b.click("#ds-send")
	time.Sleep(2 * time.Second)
	t.Logf("sent: %s; drafts %s; dicts %v", b.js(z7State), b.js(`localStorage.getItem("docket-drafts")`), z7Dicts(t, e))
	b.popUp()
	if box := b.js(popText + `.value`); box != "" {
		t.Errorf("after the recording went with it, the box opens with %q", box)
	}
}

// P4: two failed sends in a row with the box open, editing between: draft follows the box.
func TestPageFailTwiceWithAnEditBetween(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(r16Fail)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	time.Sleep(2500 * time.Millisecond)
	b.js(popText + `.focus(); ` + popText + `.setSelectionRange(999, 999)`)
	b.typeText(" and B")
	b.click("#ds-send")
	time.Sleep(2500 * time.Millisecond)
	t.Logf("after 2nd fail: %s; drafts %s; returned %s", b.js(z7State), b.js(`localStorage.getItem("docket-drafts")`), b.js(`localStorage.getItem("docket-returned")`))
	b.show("page", "dk-brow0001")
	b.popUp()
	box := b.js(popText + `.value`)
	if box != "Question A and B" {
		t.Errorf("after reload: box %q", box)
	}
}

// P6: a card changed, the list changed (pill up, the 5 s check refreshing every time); the
// list's fetch is slow (1.5 s, a phone). You press Refresh while one of those checks is fetching.
func TestPageRefreshPressedDuringABackgroundRefresh(t *testing.T) {
	_, b := r15IdeasReview(t)
	b.key("Escape")
	b.until("the card", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.focus(); x.value = "SPOKEN WORDS, HALF FIXED"; x.dispatchEvent(new Event("input", { bubbles: true })); x.blur(); } 1`)
	b.js(`fetch("/dictation", { method: "POST", headers: { "X-Requested-With": "fetch" }, body: new URLSearchParams({ id: "dict-zz19new0", source: "text", text: "A NEW IDEA FROM THE PHONE", project: "" }) }).then((r) => r.status)`)
	b.js(`{ const f = window.fetch; window.listing = 0; window.fetch = async (u, o) => { const p = String(u); if (!(o && o.method) && p === location.pathname + location.search) { window.listing++; await new Promise((ok) => setTimeout(ok, 1500)); const r = await f(u, o); window.listing--; return r; } return f(u, o); }; } 1`)
	b.until("a background refresh fetching", `window.listing > 0`)
	b.js(`window.said = []; document.querySelector("[data-refresh]").click(); 1`)
	time.Sleep(3 * time.Second)
	said := b.js(`window.said.join(" | ")`)
	t.Logf("pill hidden=%s; toasts %q", b.js(`document.querySelector(".updated").hidden`), said)
	if !strings.Contains(said, "isn't sent yet") {
		t.Errorf("Refresh pressed during a background check: nothing happens and nothing says why (%q)", said)
	}
}

// Refresh pressed while a background refresh is fetching, with a card's box
// in use (which holds back a background redraw, not yours): the page is
// redrawn.
func TestPageRefreshPressedDuringABackgroundRefreshRedraws(t *testing.T) {
	_, b := r15IdeasReview(t)
	b.key("Escape")
	b.until("the card", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.js(`fetch("/dictation", { method: "POST", headers: { "X-Requested-With": "fetch" }, body: new URLSearchParams({ id: "dict-zz19new1", source: "text", text: "A NEW IDEA FROM THE PHONE", project: "" }) }).then((r) => r.status)`)
	b.js(`document.querySelector("form.ia-d textarea").focus(); 1`) // (unchanged)
	b.js(`{ const f = window.fetch; window.listing = 0; window.fetch = async (u, o) => { const p = String(u); if (!(o && o.method) && p === location.pathname + location.search) { window.listing++; await new Promise((ok) => setTimeout(ok, 1500)); const r = await f(u, o); window.listing--; return r; } return f(u, o); }; } 1`)
	b.until("a background refresh fetching", `window.listing > 0`)
	b.js(`document.querySelector("[data-refresh]").click(); 1`) // (focus stays in the card)
	b.until("the new idea", `document.querySelector("main").innerText.includes("A NEW IDEA FROM THE PHONE")`)
}

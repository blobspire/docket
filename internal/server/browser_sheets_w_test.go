package server

// Review round 18: each test failed before its fix.

import (
	"strings"
	"testing"
	"time"
)

// A1: a typed question whose send fails while the box is still open (the
// error shows, the box keeps it). You close the pop-up and open it again.
func TestPageAFailedSendThenClose(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(r16Fail)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	time.Sleep(2500 * time.Millisecond)
	t.Logf("after fail: %s; drafts %s; returned %s", b.js(z7State), b.js(`localStorage.getItem("docket-drafts")`), b.js(`localStorage.getItem("docket-returned")`))
	b.key("Escape")
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("reopened: %s; drafts %s", b.js(z7State), b.js(`localStorage.getItem("docket-drafts")`))
	if !strings.Contains(box, "Question A") {
		t.Errorf("LOST: failed send, closed, reopened: box %q", box)
	}
}

// A2: same, but the page goes (reload) with the failed question in the box.
func TestPageAFailedSendThenReload(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(r16Fail)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	time.Sleep(2500 * time.Millisecond)
	b.show("page", "dk-brow0001")
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("after reload: %s; drafts %s; returned %s", b.js(z7State), b.js(`localStorage.getItem("docket-drafts")`), b.js(`localStorage.getItem("docket-returned")`))
	if !strings.Contains(box, "Question A") {
		t.Errorf("LOST: failed send, reload: box %q", box)
	}
}

// A3: network failure (fetch rejects) while the box is open, then close.
func TestPageAnUnreachableSendThenClose(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/act") ? new Promise((_, no) => setTimeout(() => no(new TypeError("Failed to fetch")), 1000)) : f(u, o); } 1`)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	time.Sleep(2500 * time.Millisecond)
	t.Logf("after fail: %s", b.js(z7State))
	b.key("Escape")
	b.popUp()
	box := b.js(popText + `.value`)
	if !strings.Contains(box, "Question A") {
		t.Errorf("LOST: unreachable send, closed, reopened: box %q", box)
	}
}

// B1: a card you changed whose Send fails: which message is left on screen?
func TestPageAChangedCardsFailureIsShown(t *testing.T) {
	_, b := r15IdeasReview(t)
	b.key("Escape")
	b.until("the card", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/do/send") ? Promise.resolve(new Response(JSON.stringify({ error: "WHY IT FAILED" }), { status: 409 })) : f(u, o); } 1`)
	b.click("form.ia-d textarea")
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.setSelectionRange(999, 999); } 1`)
	b.typeText(" FIXED")
	b.click("form.ia-d button.pri")
	time.Sleep(1500 * time.Millisecond)
	shown := b.js(`document.querySelector("#toast").hidden ? "(hidden)" : document.querySelector("#toast-t").textContent`)
	t.Logf("toasts %s; on screen now %q", b.js(`window.said.join(" | ")`), shown)
	if !strings.Contains(shown, "WHY IT FAILED") {
		t.Errorf("the failure's reason is replaced on screen by %q", shown)
	}
}

// C1: a malformed returned entry for the item (an object, not a list) is
// already in storage; a question that doesn't get there, with the pop-up
// closed meanwhile. Is it kept ("ignores malformed values")?
func TestPageAMalformedReturnedEntry(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`window.said = []; new MutationObserver(() => { const s = document.querySelector("#toast-t").textContent; if (s && s !== window.said.at(-1)) window.said.push(s); }).observe(document.querySelector("#toast"), { subtree: true, childList: true, characterData: true, attributes: true }); 1`)
	b.js(`localStorage.setItem("docket-returned", JSON.stringify({ "dk-brow0001": { t: "odd" } })); 1`)
	b.js(r16Fail)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	time.Sleep(2 * time.Second)
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("%s; returned %s; toasts %s", b.js(z7State), b.js(`localStorage.getItem("docket-returned")`), b.js(`window.said.join(" | ")`))
	if !strings.Contains(box, "Question A") {
		t.Errorf("LOST with a malformed returned entry: box %q", box)
	}
}

// What you add to a recording you're checking isn't the item's typed draft:
// closed unsent, it stays with the recording on the Ideas page, and the box
// opens empty.
func TestPageEditingARecordingUnderReviewIsntADraft(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.record(true) // (you check it before it goes)
	b.click("#ds-rec")
	b.until("its words, to check", popText+`.value.includes("DELETE THE OLD RUNS") && !`+popText+`.readOnly`)
	b.js(popText + `.focus(); ` + popText + `.setSelectionRange(999, 999)`)
	b.typeText(" EXTRA")
	b.key("Escape")
	time.Sleep(time.Second)
	b.popUp()
	if box := b.js(popText + `.value`); box != "" {
		t.Errorf("the recording came back as a typed draft: box %q; dicts %v", box, z7Dicts(t, e))
	}
}

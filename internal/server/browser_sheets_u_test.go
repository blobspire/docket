package server

// Review round 17: each test failed before its fix, or covers a rule no
// other test did.

// Review round 17 probes: the Ideas page with a card you changed.

import (
	"strings"
	"testing"
	"time"
)

// C1: you change a card and leave it (to finish later). A new idea comes in;
// the pill says the list changed; you press its Refresh. Does the page
// update?
func TestPageRefreshWithAChangedCard(t *testing.T) {
	_, b := r15IdeasReview(t)
	b.key("Escape")
	b.until("the card", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.focus(); x.value = "SPOKEN WORDS, HALF FIXED"; x.dispatchEvent(new Event("input", { bubbles: true })); x.blur(); } 1`)
	t.Logf("new idea: %s", b.js(`fetch("/dictation", { method: "POST", headers: { "X-Requested-With": "fetch" }, body: new URLSearchParams({ id: "dict-zz17new0", source: "text", text: "A NEW IDEA FROM THE PHONE", project: "" }) }).then(async (r) => r.status + " " + await r.text())`))
	time.Sleep(7 * time.Second)
	t.Logf("v0 %s; server %s; pill hidden %s", b.js(`document.body.dataset.version`), b.js(`fetch("/api/version").then((r) => r.text())`), b.js(`document.querySelector(".updated")?.hidden`))
	b.js(`document.querySelector("[data-refresh]").click()`)
	time.Sleep(3 * time.Second)
	page := b.js(`document.querySelector("main").innerText`)
	t.Logf("pill hidden=%s; card %q; toasts %s", b.js(`document.querySelector(".updated").hidden`), b.js(`document.querySelector("form.ia-d textarea").value`), b.js(`window.said.join(" | ")`))
	// Your change is kept, and Refresh says why it can't redraw yet.
	if card := b.js(`document.querySelector("form.ia-d textarea").value`); card != "SPOKEN WORDS, HALF FIXED" {
		t.Errorf("your change is gone: %q", card)
	}
	if said := b.js(`window.said.join(" | ")`); !strings.Contains(said, "isn't sent yet") {
		t.Errorf("REFRESH DOES NOTHING and nothing says why: %s (page %q)", said, page)
	}
	// Put back as it was, the page catches up.
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.value = x.defaultValue; } 1`)
	b.js(`document.querySelector("[data-refresh]").click()`)
	b.until("the new idea", `document.querySelector("main").innerText.includes("A NEW IDEA FROM THE PHONE")`)
}

// C2: the card you changed was sent meanwhile (from the pop-up, or another
// C1's control: the same without changing the card.
func TestPageRefreshWithoutAChangedCard(t *testing.T) {
	_, b := r15IdeasReview(t)
	b.key("Escape")
	b.until("the card", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	t.Logf("new idea: %s", b.js(`fetch("/dictation", { method: "POST", headers: { "X-Requested-With": "fetch" }, body: new URLSearchParams({ id: "dict-zz17new0", source: "text", text: "A NEW IDEA FROM THE PHONE", project: "" }) }).then(async (r) => r.status + " " + await r.text())`))
	time.Sleep(7 * time.Second)
	if page := b.js(`document.querySelector("main").innerText`); !strings.Contains(page, "A NEW IDEA FROM THE PHONE") {
		t.Errorf("control: not shown")
	}
}

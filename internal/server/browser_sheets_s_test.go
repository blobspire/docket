package server

// Review round 16: each test failed before its fix, or covers a rule no
// other test did.

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// P1: Z5 with a real mouse (focus goes to the Send button): the card's Send
// is held back because you edited it before the pop-up's save landed. Is
// your edit still on the card a version poll later?
func TestPageTheHeldBackCardKeepsYourEditOnARealClick(t *testing.T) {
	e, b := r15IdeasReview(t)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/do/save") ? new Promise((ok) => setTimeout(() => ok(f(u, o)), 3000)) : f(u, o); } 1`)
	b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
	b.typeText(" MORE")
	b.key("Escape")
	b.until("the card, drawn before the save lands", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.click("form.ia-d textarea")
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.setSelectionRange(999, 999); } 1`)
	b.typeText(" FIXED")
	b.click("form.ia-d button.pri")
	t.Logf("active after click: %s", b.js(`document.activeElement.tagName + "." + document.activeElement.className`))
	time.Sleep(4 * time.Second)
	t.Logf("4s: card %q; toasts %s", b.js(`String(document.querySelector("form.ia-d textarea")?.value)`), b.js(`window.said.join(" | ")`))
	time.Sleep(8 * time.Second) // a version poll or two
	card := b.js(`String(document.querySelector("form.ia-d textarea")?.value)`)
	t.Logf("dicts %v; card %q; toasts %s", z6Dicts(t, e), card, b.js(`window.said.join(" | ")`))
	if card != "SPOKEN WORDS FIXED\n\nMORE" {
		t.Errorf("YOUR CARD EDIT is gone unseen: the card says %q", card)
	}
	// Its buttons work, and once it's sent the card goes.
	b.click("form.ia-d button.pri")
	b.until("sent and gone", `!document.querySelector("form.ia-d")`)
	if ds := z6Dicts(t, e); !z6Has(ds, "FIXED") || !z6Has(ds, "sent") {
		t.Errorf("sent: %v", ds)
	}
}

// A card you changed whose Send fails can be sent again.
func TestPageAChangedCardThatFailsCanBeSentAgain(t *testing.T) {
	e, b := r15IdeasReview(t)
	b.key("Escape")
	b.until("the card", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.js(`{ const f = window.fetch; let n = 0; window.fetch = (u, o) => String(u).includes("/do/send") && n++ === 0 ? Promise.resolve(new Response(JSON.stringify({ error: "nope" }), { status: 500 })) : f(u, o); } 1`)
	b.click("form.ia-d textarea")
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.setSelectionRange(999, 999); } 1`)
	b.typeText(" FIXED")
	b.click("form.ia-d button.pri")
	b.until("it failed", `window.said.some((s) => s.includes("nope"))`)
	b.until("its Send works again", `!document.querySelector("form.ia-d button.pri").disabled`)
	b.click("form.ia-d button.pri")
	b.until("sent and gone", `!document.querySelector("form.ia-d")`)
	if ds := z6Dicts(t, e); !z6Has(ds, "FIXED") || !z6Has(ds, "sent") {
		t.Errorf("sent: %v", ds)
	}
}

// P2: the save lands while the stale card is unfocused; you then click into
// it, fix a word and Send with the mouse. You're told the addition is in the
// card: is your fix still there after a poll?
func TestPageAStaleCardFixedThenARealClick(t *testing.T) {
	e, b := r15IdeasReview(t)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/do/save") ? new Promise((ok) => setTimeout(() => ok(f(u, o)), 1500)) : f(u, o); } 1`)
	b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
	b.typeText(" MORE")
	b.key("Escape")
	b.until("the card, drawn before the save lands", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.click("form.ia-d textarea") // you start checking it
	for end := time.Now().Add(10 * time.Second); !z6Has(z6Dicts(t, e), "MORE") && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
	}
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.setSelectionRange(999, 999); } 1`)
	b.typeText(" FIXED")
	b.click("form.ia-d button.pri")
	time.Sleep(1 * time.Second)
	t.Logf("1s: card %q; toasts %s", b.js(`String(document.querySelector("form.ia-d textarea")?.value)`), b.js(`window.said.join(" | ")`))
	time.Sleep(8 * time.Second)
	card := b.js(`String(document.querySelector("form.ia-d textarea")?.value)`)
	t.Logf("dicts %v; card %q; toasts %s", z6Dicts(t, e), card, b.js(`window.said.join(" | ")`))
	if !strings.Contains(card, "FIXED") {
		t.Errorf("YOUR CARD EDIT is gone unseen: the card says %q", card)
	}
}

// P3: told the addition is in your card, you take it out again (you don't
// want it) and Send. Does it send, or put it back again?
func TestPageTakeTheAdditionOutAndSend(t *testing.T) {
	e, b := r15IdeasReview(t)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/do/save") ? new Promise((ok) => setTimeout(() => ok(f(u, o)), 1500)) : f(u, o); } 1`)
	b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
	b.typeText(" MORE")
	b.key("Escape")
	b.until("the card, drawn before the save lands", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.js(`document.querySelector("form.ia-d textarea").focus()`)
	for end := time.Now().Add(10 * time.Second); !z6Has(z6Dicts(t, e), "MORE") && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
	}
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.value = "SPOKEN WORDZ"; x.dispatchEvent(new Event("input", { bubbles: true })); } 1`)
	b.js(`document.querySelector("form.ia-d button.pri").click()`)
	time.Sleep(1500 * time.Millisecond)
	t.Logf("first Send: card %q; toasts %s", b.js(`String(document.querySelector("form.ia-d textarea")?.value)`), b.js(`window.said.join(" | ")`))
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.value = "SPOKEN WORDZ"; x.dispatchEvent(new Event("input", { bubbles: true })); } 1`)
	b.js(`document.querySelector("form.ia-d button.pri").click()`)
	time.Sleep(1500 * time.Millisecond)
	ds := z6Dicts(t, e)
	t.Logf("dicts %v; toasts %s", ds, b.js(`window.said.join(" | ")`))
	// The second Send goes as you left it.
	if !z6Has(ds, "sent") || z6Has(ds, "MORE") {
		t.Errorf("CAN'T SEND without the addition: %v", ds)
	}
}

// P4: CI's failure at 300 ms, on a slow machine (CPU throttled).
func TestPageTheIdeasCardUnderThePopUpSlowCPU(t *testing.T) {
	for _, rate := range []int{4, 8} {
		t.Run(strings.Repeat("x", rate), func(t *testing.T) {
			e, b := z6Ideas(t)
			time.Sleep(1500 * time.Millisecond)
			b.call("Page.navigate", map[string]any{"url": b.url + "/ideas"})
			b.until("ideas loads", `location.pathname === "/ideas" && document.readyState === "complete" && window.docketDictate`)
			b.js(`window.said = []; new MutationObserver(() => { const s = document.querySelector("#toast-t").textContent; if (s && s !== window.said.at(-1)) window.said.push(s); }).observe(document.querySelector("#toast"), { subtree: true, childList: true, characterData: true, attributes: true }); 1`)
			b.js(`document.querySelector("button.nw[data-dictate]").click()`)
			b.until("open", `!document.querySelector("#dscrim").hidden`)
			b.js(`{ const auto = document.querySelector("#ds-auto"); if (auto.checked) auto.click(); }`)
			b.click("#ds-rec")
			b.until("it records", z6Rec)
			time.Sleep(700 * time.Millisecond)
			b.click("#ds-rec")
			b.until("words", popText+`.value === "SPOKEN WORDS"`)
			b.call("Emulation.setCPUThrottlingRate", map[string]any{"rate": rate})
			time.Sleep(6 * time.Second)
			b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
			b.typeText(" MORE")
			b.key("Escape")
			time.Sleep(300 * time.Millisecond)
			t.Logf("card after close: %q", b.js(`String(document.querySelector("form.ia-d textarea")?.value)`))
			b.js(`document.querySelector("form.ia-d button.pri")?.click()`)
			time.Sleep(4000 * time.Millisecond)
			ds := z6Dicts(t, e)
			t.Logf("after Send: %v; toasts %s", ds, b.js(`window.said.join(" | ")`))
			if !z6Has(ds, "MORE") {
				t.Errorf("LOST: %v", ds)
			}
		})
	}
}

// P5 (guards !ta.defaultValue.includes(more)): the card drawn after the save
// landed shows your addition; you take it out on the card and Send. It goes
// as you left it.
func TestPageAFreshCardWithoutTheAddition(t *testing.T) {
	e, b := r15IdeasReview(t)
	b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
	b.typeText(" MORE")
	b.key("Escape")
	b.until("the card, drawn after the save", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS MORE"`)
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.focus(); x.value = "SPOKEN WORDZ"; x.dispatchEvent(new Event("input", { bubbles: true })); } 1`)
	b.js(`document.querySelector("form.ia-d button.pri").click()`)
	time.Sleep(2 * time.Second)
	ds := z6Dicts(t, e)
	t.Logf("dicts %v; toasts %s", ds, b.js(`window.said.join(" | ")`))
	if !z6Has(ds, "sent auto=false") || !z6Has(ds, `text="SPOKEN WORDZ"`) { // (its length varies with the machine)
		t.Errorf("NOT SENT as you left it: %v", ds)
	}
}

// P6: you change a word of what you said in the pop-up (not only add to
// it); the card was drawn before that got there, and you fix the card too.
// What does the card get?
func TestPageAStaleCardPopUpEditedInTheMiddle(t *testing.T) {
	e, b := r15IdeasReview(t)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/do/save") ? new Promise((ok) => setTimeout(() => ok(f(u, o)), 3000)) : f(u, o); } 1`)
	b.js(`{ const x = ` + popText + `; x.focus(); x.value = "SPOKEN, WORDS"; x.dispatchEvent(new Event("input", { bubbles: true })); x.setSelectionRange(999, 999); }`)
	b.typeText(" MORE")
	b.key("Escape")
	b.until("the card, drawn before the save lands", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.focus(); x.value = "SPOKEN WORDZ"; x.dispatchEvent(new Event("input", { bubbles: true })); } 1`)
	b.js(`document.querySelector("form.ia-d button.pri").click()`)
	time.Sleep(5 * time.Second)
	t.Logf("dicts %v; card %q; toasts %s", z6Dicts(t, e), b.js(`String(document.querySelector("form.ia-d textarea")?.value)`), b.js(`window.said.join(" | ")`))
}

// P7 (guards !ta.value.includes(more)): told the addition is in your card,
// you Send again: it goes, with both.
func TestPageSendAgainAfterItsPutIn(t *testing.T) {
	e, b := r15IdeasReview(t)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/do/save") ? new Promise((ok) => setTimeout(() => ok(f(u, o)), 1500)) : f(u, o); } 1`)
	b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
	b.typeText(" MORE")
	b.key("Escape")
	b.until("the card, drawn before the save lands", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.focus(); x.value = "SPOKEN WORDZ"; x.dispatchEvent(new Event("input", { bubbles: true })); } 1`)
	b.js(`document.querySelector("form.ia-d button.pri").click()`)
	time.Sleep(3 * time.Second)
	b.js(`document.querySelector("form.ia-d button.pri").click()`)
	time.Sleep(2 * time.Second)
	ds := z6Dicts(t, e)
	t.Logf("dicts %v; toasts %s", ds, b.js(`window.said.join(" | ")`))
	if !z6Has(ds, "sent auto=false") || !z6Has(ds, `text="SPOKEN WORDZ`) || !z6Has(ds, "MORE") {
		t.Errorf("NOT SENT with both: %v", ds)
	}
}

// A stale card you changed to have what you added in the pop-up already
// goes as it is.
func TestPageAStaleCardThatHasTheAdditionAlreadyGoes(t *testing.T) {
	e, b := r15IdeasReview(t)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/do/save") ? new Promise((ok) => setTimeout(() => ok(f(u, o)), 1500)) : f(u, o); } 1`)
	b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
	b.typeText(" MORE")
	b.key("Escape")
	b.until("the card, drawn before the save lands", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.click("form.ia-d textarea")
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.setSelectionRange(999, 999); } 1`)
	b.typeText(" FIXED MORE")
	b.click("form.ia-d button.pri")
	b.until("sent and gone", `!document.querySelector("form.ia-d")`)
	if ds := z6Dicts(t, e); !z6Has(ds, "sent") || !z6Has(ds, "FIXED MORE") || strings.Count(fmt.Sprint(ds), "MORE") != 1 {
		t.Errorf("sent: %v", ds)
	}
}

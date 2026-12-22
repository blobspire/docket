package server

// Review round 15: each test failed before its fix, or covers a rule no
// other test did.

import (
	"strings"
	"testing"
	"time"
)

func r15IdeasReview(t *testing.T) (*env, *browser) {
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
	return e, b
}

// Z5 (round 14's F3 fix): the card's Send is held back because you edited it before
// the pop-up's save landed. Is your edit of the card still there to check?
func TestPageTheHeldBackCardKeepsYourEdit(t *testing.T) {
	e, b := r15IdeasReview(t)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/do/save") ? new Promise((ok) => setTimeout(() => ok(f(u, o)), 3000)) : f(u, o); } 1`)
	b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
	b.typeText(" MORE")
	b.key("Escape")
	b.until("the card, drawn before the save lands", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.focus(); x.value = "SPOKEN WORDZ"; x.dispatchEvent(new Event("input", { bubbles: true })); } 1`)
	b.js(`document.querySelector("form.ia-d button.pri").click()`)
	time.Sleep(5 * time.Second)
	card := b.js(`String(document.querySelector("form.ia-d textarea")?.value)`)
	t.Logf("dicts %v; card %q; toasts %s", z6Dicts(t, e), card, b.js(`window.said.join(" | ")`))
	if !strings.Contains(card, "WORDZ") || !strings.Contains(card, "MORE") {
		t.Errorf("YOUR CARD EDIT is gone unseen: the card says %q", card)
	}
}

// Z6: the card was drawn before the pop-up's save landed; the save lands (nothing
// tells the card); you then fix a word on the card and Send. Is the addition kept,
// or are you told?
func TestPageAStaleCardEditedAfterTheSaveLanded(t *testing.T) {
	e, b := r15IdeasReview(t)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/do/save") ? new Promise((ok) => setTimeout(() => ok(f(u, o)), 1500)) : f(u, o); } 1`)
	b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
	b.typeText(" MORE")
	b.key("Escape")
	b.until("the card, drawn before the save lands", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.js(`document.querySelector("form.ia-d textarea").focus()`) // you start checking it
	for end := time.Now().Add(10 * time.Second); !z6Has(z6Dicts(t, e), "MORE") && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
	}
	time.Sleep(6 * time.Second) // a version poll or two
	t.Logf("save landed: %v; card %q", z6Dicts(t, e), b.js(`String(document.querySelector("form.ia-d textarea")?.value)`))
	b.js(`{ const x = document.querySelector("form.ia-d textarea"); x.value = x.value.replace("WORDS", "WORDZ"); x.dispatchEvent(new Event("input", { bubbles: true })); } 1`)
	b.js(`document.querySelector("form.ia-d button.pri").click()`)
	time.Sleep(3 * time.Second)
	ds := z6Dicts(t, e)
	t.Logf("dicts %v; toasts %s", ds, b.js(`window.said.join(" | ")`))
	if !z6Has(ds, "MORE") && !strings.Contains(b.js(`window.said.join(" | ")`), "in this card now") {
		t.Errorf("LOST the pop-up's addition, not told: %v", ds)
	}
}

// Z6b: Z6 without a held save: a phone link with some latency. Is the card first
// drawn without the addition (so editing it within a poll's time loses it)?
func TestPageTheCardCatchesUpAfterClose(t *testing.T) {
	for _, lat := range []int{0, 150, 400} {
		t.Run(time.Duration(lat*int(time.Millisecond)).String(), func(t *testing.T) {
			e, b := r15IdeasReview(t)
			b.js(`window.cards = []; new MutationObserver(() => { const x = document.querySelector("form.ia-d textarea"); const v = x ? x.value : "none"; if (v !== window.cards.at(-1)) window.cards.push(v); }).observe(document.body, { subtree: true, childList: true }); 1`)
			b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
			b.typeText(" MORE")
			b.call("Network.enable", map[string]any{})
			b.call("Network.emulateNetworkConditions", map[string]any{"offline": false, "latency": lat, "downloadThroughput": -1, "uploadThroughput": -1})
			b.key("Escape")
			time.Sleep(3 * time.Second)
			t.Logf("cards drawn: %s; dicts %v", b.js(`JSON.stringify(window.cards)`), z6Dicts(t, e))
			// A card drawn before the save got there catches up once it does.
			if c := b.js(`String(window.cards.at(-1))`); !strings.Contains(c, "MORE") {
				t.Errorf("the card still says %q", c)
			}
		})
	}
}

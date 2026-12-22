package server

import (
	"testing"
	"time"
)

// idea checked in the pop-up on the Ideas page; its card is drawn under
// the pop-up while you check it; added to, closed, and the card's Send
// pressed a moment later.
func TestPageTheIdeasCardUnderThePopUp(t *testing.T) {
	for _, wait := range []int{300, 1500, 4000} {
		t.Run(time.Duration(wait*int(time.Millisecond)).String(), func(t *testing.T) {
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
			time.Sleep(6 * time.Second)
			t.Logf("card under the pop-up: %q", b.js(`String(document.querySelector("form.ia-d textarea")?.value)`))
			b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
			b.typeText(" MORE")
			b.key("Escape")
			time.Sleep(time.Duration(wait) * time.Millisecond)
			t.Logf("card after close: %q", b.js(`String(document.querySelector("form.ia-d textarea")?.value)`))
			b.js(`document.querySelector("form.ia-d button.pri")?.click()`)
			time.Sleep(1500 * time.Millisecond)
			ds := z6Dicts(t, e)
			t.Logf("after Send: %v; toasts %s", ds, b.js(`window.said.join(" | ")`))
			if !z6Has(ds, "MORE") {
				t.Errorf("LOST: %v", ds)
			}
		})
	}
}

// CI (round 13's merge): the card drawn before what you added in the pop-up
// reached docket, and its Send pressed then, sent the card's words in place
// of yours. It waits for the save, and sends what docket has.
func TestPageTheIdeasCardSentBeforeTheSaveLands(t *testing.T) {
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
	b.js(`document.querySelector("form.ia-d button.pri").click()`)
	time.Sleep(6 * time.Second)
	if ds := z6Dicts(t, e); !z6Has(ds, "MORE") {
		t.Errorf("LOST: %v", ds)
	}
}

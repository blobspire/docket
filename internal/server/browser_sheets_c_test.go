package server

import (
	"testing"
	"time"
)

// An idea checked in the pop-up on the Ideas page, added to, closed; then
// the Ideas page's own Send.
func TestPageTheIdeasPageHasWhatYouAdded(t *testing.T) {
	for _, when := range []string{"settled", "at-once"} {
		t.Run(when, func(t *testing.T) {
			e, b := z6Ideas(t)
			time.Sleep(1500 * time.Millisecond) // (navigating while the first page creates its storage leaves it hanging)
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
			time.Sleep(3 * time.Second)
			t.Logf("stopped: %s; %v; auto=%s", b.js(z6State), z6Dicts(t, e), b.js(`document.querySelector("#ds-auto").checked`))
			b.until("words", popText+`.value === "SPOKEN WORDS"`)
			b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
			b.typeText(" MORE")
			b.key("Escape")
			if when == "settled" {
				time.Sleep(7 * time.Second)
			} else {
				b.until("the card", `document.querySelector("form.ia-d textarea")`)
			}
			t.Logf("card: %q", b.js(`document.querySelector("form.ia-d textarea")?.value`))
			t.Logf("dicts: %v", z6Dicts(t, e))
			b.js(`document.querySelector("form.ia-d button.pri").click()`)
			time.Sleep(1500 * time.Millisecond)
			ds := z6Dicts(t, e)
			t.Logf("after Send: %v; toasts %s", ds, b.js(`window.said.join(" | ")`))
			if !z6Has(ds, "MORE") {
				t.Errorf("%v", ds)
			}
		})
	}
}

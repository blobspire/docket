package server

import (
	"testing"
	"time"
)

// Review round 14, P5: added to while transcribing, closed; the words reach docket and its
// card is drawn while this page still waits for its upload's answer (so the
// save hasn't started); Send on the card.
func TestPageTheIdeasCardSentBeforeTheSaveStarts(t *testing.T) {
	e, b := z6Ideas(t)
	time.Sleep(1500 * time.Millisecond)
	b.call("Page.navigate", map[string]any{"url": b.url + "/ideas"})
	b.until("ideas loads", `location.pathname === "/ideas" && document.readyState === "complete" && window.docketDictate`)
	b.js(`{ const f = window.fetch; window.hold = true; window.fetch = async (u, o) => { const r = await f(u, o); if (String(u).endsWith("/finish")) while (window.hold) await new Promise((ok) => setTimeout(ok, 50)); return r; }; } 1`)
	b.js(`document.querySelector("button.nw[data-dictate]").click()`)
	b.until("open", `!document.querySelector("#dscrim").hidden`)
	b.js(`{ const auto = document.querySelector("#ds-auto"); if (auto.checked) auto.click(); }`)
	b.click("#ds-rec")
	b.until("it records", z6Rec)
	time.Sleep(700 * time.Millisecond)
	b.click("#ds-rec")
	b.until("transcribing", `document.querySelector("#ds-msg").textContent.includes("Transcribing")`)
	b.js(popText + `.focus()`)
	b.typeText("MORE")
	b.key("Escape")
	b.until("the card", `document.querySelector("form.ia-d textarea")?.value === "SPOKEN WORDS"`)
	b.js(`document.querySelector("form.ia-d button.pri").click()`)
	time.Sleep(1500 * time.Millisecond)
	b.js(`window.hold = false`)
	time.Sleep(5 * time.Second)
	ds := z6Dicts(t, e)
	t.Logf("dicts %v; toast %s", ds, b.js(`String(document.querySelector("#toast-t")?.textContent)`))
	if !z6Has(ds, "MORE") {
		t.Errorf("LOST: %v", ds)
	}
}

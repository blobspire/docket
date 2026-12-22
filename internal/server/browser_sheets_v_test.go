package server

// Review round 17: each test failed before its fix, or covers a rule no
// other test did.

// Review round 17 probes: stored drafts and returned questions.

import (
	"strings"
	"testing"
	"time"
)

// D1: a kept draft, opened and added to, then sent from the box. Does the
// old draft come back in the box (it was sent, inside the longer question)?
func TestPageASentDraftDoesntComeBack(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.popUp()
	b.typeText("Question A")
	b.key("Escape")
	t.Logf("stored after close: %s", b.js(`localStorage.getItem("docket-drafts")`))
	b.popUp()
	b.js(`{ const x = ` + popText + `; x.setSelectionRange(999, 999); } 1`)
	b.typeText(" and B")
	b.click("#ds-send")
	b.until("sent, closed", popTitle+`.includes("closed")`)
	time.Sleep(500 * time.Millisecond)
	t.Logf("stored after send: %s; asked %q", b.js(`localStorage.getItem("docket-drafts")`), asked(t, e))
	b.popUp()
	box := b.js(popText + `.value`)
	b.key("Escape")
	b.show("page", "dk-brow0001")
	b.popUp()
	box2 := b.js(popText + `.value`)
	if box != "" || box2 != "" {
		t.Errorf("A SENT QUESTION IS BACK in the box: %q, after a reload %q", box, box2)
	}
}

// D2: another tab sends the draft both tabs showed; this tab only closes its
// pop-up (nothing changed here). Does the sent draft come back?
func TestPageAnotherTabsSentDraftDoesntComeBack(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`localStorage.setItem("docket-drafts", JSON.stringify({ "dk-brow0001": "Question A" })); 1`)
	b.popUp()
	t.Logf("box: %q", b.js(popText+`.value`))
	// The other tab sends it: its send deletes the draft.
	b.js(`localStorage.setItem("docket-drafts", "{}"); 1`)
	b.key("Escape")
	st := b.js(`localStorage.getItem("docket-drafts")`)
	if strings.Contains(st, "Question A") {
		t.Errorf("SENT IN THE OTHER TAB, BACK AS A DRAFT: %s", st)
	}
}

// fillStorage fills this origin's localStorage, leaving its keys as they are.
const fillStorage = `(() => { let n = 1 << 22; let i = 0; while (n >= 1) { try { localStorage.setItem("zzfill" + i, "x".repeat(n)); i++; } catch (_) { n = Math.floor(n / 2); } } try { localStorage.setItem("zzprobe", "xxxxxxxxxx"); return "not full"; } catch (_) { return "full, " + i + " fillers"; } })()`

// D3: storage full (other keys in it already). A question that didn't get
// there, with the pop-up closed: "kept for you to send again". Is it?
func TestPageFullStorageKeepsAReturnedQuestion(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`localStorage.setItem("docket-returned", JSON.stringify({ "dk-other": [{ t: "Q", n: 1 }] })); 1`)
	t.Logf("fill: %s", b.js(fillStorage))
	b.js(r16Fail)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	time.Sleep(2 * time.Second)
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("%s; storage %s", b.js(z7State), b.js(`localStorage.getItem("docket-returned")`))
	if !strings.Contains(box, "Question A") {
		t.Errorf("LOST with full storage (told it's kept): box %q", box)
	}
}

// D4: storage full, a draft already kept for another item. You type a
// question, close, open again: is it there?
func TestPageFullStorageKeepsADraft(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`localStorage.setItem("docket-drafts", JSON.stringify({ "dk-other": "Q" })); 1`)
	t.Logf("fill: %s", b.js(fillStorage))
	b.popUp()
	b.typeText("Question A")
	b.key("Escape")
	b.popUp()
	box := b.js(popText + `.value`)
	if box != "Question A" {
		t.Errorf("DRAFT LOST with full storage: box %q", box)
	}
}

// D5: no localStorage at all (it throws): drafts and returned questions are
// kept for this page.
func TestPageNoStorageKeepsDraftsForThePage(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `Object.defineProperty(window, "localStorage", { get() { throw new Error("denied"); } });`})
	b.show("page", "dk-brow0001")
	b.js(`window.said = []; new MutationObserver(() => { const s = document.querySelector("#toast-t").textContent; if (s && s !== window.said.at(-1)) window.said.push(s); }).observe(document.querySelector("#toast"), { subtree: true, childList: true, characterData: true, attributes: true }); 1`)
	b.popUp()
	b.typeText("Draft one")
	b.key("Escape")
	b.popUp()
	if box := b.js(popText + `.value`); box != "Draft one" {
		t.Errorf("no storage: draft %q", box)
	}
	b.js(`{ const x = ` + popText + `; x.value = ""; } 1`)
	b.js(r16Fail)
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	time.Sleep(2 * time.Second)
	b.popUp()
	if box := b.js(popText + `.value`); !strings.Contains(box, "Question A") {
		t.Errorf("no storage: returned lost: %q (%s)", box, b.js(z7State))
	}
}

// D6: a question that didn't get there is given back in the open box; the
// page goes (reload) before you close the pop-up. Is it still kept?
func TestPageAReturnedQuestionShownThenThePageGoes(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(r16Fail)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	time.Sleep(2 * time.Second)
	b.popUp()
	t.Logf("shown: %s", b.js(z7State))
	b.show("page", "dk-brow0001") // reload with the pop-up open
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("after reload: %s; drafts %s; returned %s", b.js(z7State), b.js(`localStorage.getItem("docket-drafts")`), b.js(`localStorage.getItem("docket-returned")`))
	if !strings.Contains(box, "Question A") {
		t.Errorf("LOST: shown in the box, then the page reloaded: box %q", box)
	}
}

// D7: a draft for one item doesn't show on another.
func TestPageADraftStaysWithItsItem(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.popUp()
	b.typeText("For one")
	b.key("Escape")
	b.show("page", "dk-brow0002")
	b.js(`document.querySelector(".sheet .sh-h [data-ask-agent]")?.click()`)
	time.Sleep(time.Second)
	t.Logf("%s", b.js(z7State))
	if box := b.js(popText + `.value`); strings.Contains(box, "For one") {
		t.Errorf("ANOTHER ITEM'S DRAFT: %q", box)
	}
}

// D1b: D1, then on a later visit you tap the mic for a new question and
// speak (Send right away, the default). Is the old question asked again?
func TestPageASentDraftDoesntGoAgainWithTheNextRecording(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.popUp()
	b.typeText("Question A")
	b.key("Escape")
	b.popUp()
	b.js(`{ const x = ` + popText + `; x.setSelectionRange(999, 999); } 1`)
	b.typeText(" and B")
	b.click("#ds-send")
	b.until("sent, closed", popTitle+`.includes("closed")`)
	b.show("page", "dk-brow0001") // later
	b.popUp()
	t.Logf("box on opening: %q; auto %s", b.js(popText+`.value`), b.js(`document.querySelector("#ds-auto")?.checked`))
	b.click("#ds-rec")
	b.until("it records", `document.querySelector("#ds-rec").classList.contains("on")`)
	time.Sleep(1500 * time.Millisecond)
	b.click("#ds-rec")
	b.until("sent, closed", popTitle+`.includes("closed")`)
	var got []string
	for end := time.Now().Add(15 * time.Second); len(got) < 2 && time.Now().Before(end); {
		got = asked(t, e)
	}
	t.Logf("asked %q", got)
	n := 0
	for _, a := range got {
		n += strings.Count(a, "Question A")
	}
	if n > 1 {
		t.Errorf("ASKED TWICE: %q", got)
	}
}

// D8: this tab's pop-up for the item was opened (empty) before another tab
// kept a draft for it; you close this one without typing. Is the other
// tab's draft kept?
func TestPageClosingAnEmptyBoxKeepsAnotherTabsDraft(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.popUp()
	b.js(`localStorage.setItem("docket-drafts", JSON.stringify({ "dk-brow0001": "Typed in the other tab" })); 1`)
	b.key("Escape")
	st := b.js(`localStorage.getItem("docket-drafts")`)
	if !strings.Contains(st, "other tab") {
		t.Errorf("THE OTHER TAB'S DRAFT IS GONE: %s", st)
	}
}

// What you type for an item is kept as you type it: the page going with the
// pop-up open doesn't lose it.
func TestPageATypedQuestionThenThePageGoes(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.popUp()
	b.typeText("Half a question")
	b.show("page", "dk-brow0001") // reload with the pop-up open
	b.popUp()
	if box := b.js(popText + `.value`); box != "Half a question" {
		t.Errorf("LOST: typed, then the page reloaded: box %q", box)
	}
}

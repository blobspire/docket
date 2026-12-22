package server

// Review round 16: each test failed before its fix, or covers a rule no
// other test did.

import (
	"strings"
	"testing"
	"time"
)

const r16Fail = `{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/act") ? new Promise((ok) => setTimeout(() => ok(new Response(JSON.stringify({ error: "nope" }), { status: 500 })), 1000)) : f(u, o); } 1`

// R1: another tab of docket in this browser kept a question that didn't get
// there (it wrote docket-returned after this tab loaded). Here, a question
// fails too. Is the other tab's still kept?
func TestPageReturnedQuestionsInTwoTabs(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`localStorage.setItem("docket-returned", JSON.stringify({ "dk-brow0002": [{ t: "Question from the other tab", n: 1 }] })); 1`)
	b.js(r16Fail)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	time.Sleep(2 * time.Second)
	st := b.js(`localStorage.getItem("docket-returned")`)
	t.Logf("storage: %s; %s", st, b.js(z7State))
	if !strings.Contains(st, "other tab") {
		t.Errorf("LOST the other tab's returned question: storage %s", st)
	}
}

// R2: a question that didn't get there is shown back in the box; you close
// the pop-up to send it later, and go to another page and back. Still there?
func TestPageAReturnedQuestionShownThenAReload(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(r16Fail)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	time.Sleep(2 * time.Second)
	b.popUp()
	t.Logf("shown: %s", b.js(z7State))
	b.key("Escape")
	b.show("page", "dk-brow0001")
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("after reload: %s; storage %s", b.js(z7State), b.js(`localStorage.getItem("docket-returned")`))
	if !strings.Contains(box, "Question A") {
		t.Errorf("LOST after it was shown once: box %q", box)
	}
}

// R3: A reaches docket but its answer is lost; meanwhile you reopened and

// R4 (guards giveBack's keepReturned): a returned question shown and sent
// from the box isn't offered again after a reload.
func TestPageAReturnedQuestionSentIsntBackAfterAReload(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(`{ const f = window.fetch; let n = 0; window.fetch = (u, o) => (String(u).includes("/act") && n++ === 0) ? new Promise((ok) => setTimeout(() => ok(new Response(JSON.stringify({ error: "nope" }), { status: 500 })), 1000)) : f(u, o); } 1`)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	time.Sleep(2 * time.Second)
	b.popUp()
	b.click("#ds-send")
	b.until("sent, closed", popTitle+`.includes("closed")`)
	b.show("page", "dk-brow0001")
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("after reload: %s; asked %q", b.js(z7State), asked(t, e))
	if box != "" {
		t.Errorf("OFFERED AGAIN after it was sent: box %q", box)
	}
}

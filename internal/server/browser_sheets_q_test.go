package server

// Review round 15: each test failed before its fix, or covers a rule no
// other test did.

import (
	"strings"
	"testing"
	"time"
)

// Z1: A (fails slowly) then B (fails fast), both asked and both failing while the
// pop-up is closed. "returned" claims the order asked. Reopen: A first?
func TestPageReturnedQuestionsInTheOrderAsked(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`{ const f = window.fetch; let n = 0; window.fetch = (u, o) => { if (String(u).includes("/act")) { const ms = n++ === 0 ? 4000 : 500; return new Promise((ok) => setTimeout(() => ok(new Response(JSON.stringify({ error: "nope" }), { status: 500 })), ms)); } return f(u, o); }; } 1`)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	b.popUp()
	b.typeText("Question B")
	b.click("#ds-send")
	b.key("Escape")
	time.Sleep(5 * time.Second)
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("opened again: %s", b.js(z7State))
	if !strings.Contains(box, "Question A") || !strings.Contains(box, "Question B") {
		t.Errorf("LOST: %q", box)
	}
	if box != "Question A\n\nQuestion B" {
		t.Errorf("ORDER: box %q (A was asked first)", box)
	}
}

// Z2: A on its way (slowly, lands). Reopened meanwhile, you type a question that
// happens to start with A's words, and close. Is your whole question kept?
func TestPageADraftStartingWithTheQuestionOnItsWay(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/act") ? new Promise((ok) => setTimeout(() => ok(f(u, o)), 4000)) : f(u, o); } 1`)
	b.popUp()
	b.typeText("Why")
	b.click("#ds-send")
	b.key("Escape")
	b.popUp()
	b.typeText("Why did run 7 fail")
	b.key("Escape")
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("opened again: %s", b.js(z7State))
	if box != "Why did run 7 fail" {
		t.Errorf("CUT: your draft came back as %q", box)
	}
	time.Sleep(5 * time.Second)
	t.Logf("asked %v", asked(t, e))
}

// Z3: question A fails while the pop-up was closed (told "kept for you to send
// again"). The page reloads (or you go to another page and come back). Is A kept?
func TestPageAReturnedQuestionAcrossAReload(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/act") ? new Promise((ok) => setTimeout(() => ok(new Response(JSON.stringify({ error: "nope" }), { status: 500 })), 1000)) : f(u, o); } 1`)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	time.Sleep(2 * time.Second)
	t.Logf("before reload: %s", b.js(z7State))
	b.show("page", "dk-brow0001")
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("after reload: %s", b.js(z7State))
	if !strings.Contains(box, "Question A") {
		t.Errorf("LOST across a reload (told it's kept): box %q", box)
	}
}

// Z4: A fails while the reopened pop-up is recording (auto-send on). The returned
// question is put in the box mid-recording. Where does it go?
func TestPageAFailedQuestionWhileRecording(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(`{ const f = window.fetch; let n = 0; window.fetch = (u, o) => (String(u).includes("/act") && n++ === 0) ? new Promise((ok) => setTimeout(() => ok(new Response(JSON.stringify({ error: "nope" }), { status: 500 })), 2000)) : f(u, o); } 1`)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	b.record(false)
	time.Sleep(2500 * time.Millisecond) // A fails while recording
	t.Logf("A failed while recording: %s", b.js(z7State))
	b.click("#ds-rec")
	time.Sleep(6 * time.Second)
	t.Logf("after: %s", b.js(z7State))
	ds := z7Dicts(t, e)
	a := asked(t, e)
	t.Logf("dicts %v asked %v", ds, a)
	all := strings.Join(ds, " ") + strings.Join(a, " ")
	if !strings.Contains(all, "Question A") {
		b.popUp()
		if box := b.js(popText + `.value`); !strings.Contains(box, "Question A") {
			t.Errorf("LOST: %q", box)
		}
	}
}

// Z10: A reaches docket but its answer is lost (slowly); meanwhile B, asked in the
// reopened pop-up, lands. A comes back as "didn't get there"; you send it again
// as it is. Is A asked once?
func TestPageALostReplyResentAfterAnotherLanded(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.js(`{ const f = window.fetch; let n = 0; window.fetch = (u, o) => { if (String(u).includes("/act") && n++ === 0) return f(u, o).then(() => new Promise((_, no) => setTimeout(() => no(new TypeError("Failed to fetch")), 3000))); return f(u, o); }; } 1`)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	b.popUp()
	b.typeText("Question B")
	b.click("#ds-send")
	b.until("B landed, closed", popTitle+`.includes("closed")`)
	time.Sleep(3500 * time.Millisecond) // A's answer is lost
	b.popUp()
	t.Logf("opened again: %s", b.js(z7State))
	if b.js(popText+`.value`) != "Question A" {
		t.Fatalf("box %q", b.js(popText+`.value`))
	}
	b.click("#ds-send")
	b.until("sent, closed", popTitle+`.includes("closed")`)
	a := asked(t, e)
	t.Logf("asked %q", a)
	if n := strings.Count(strings.Join(a, "|"), "Question A"); n != 1 {
		t.Errorf("TWICE: A asked %d times", n)
	}
}

// The same question asked again on purpose, after the first landed, is
// asked again (a send's name is the question's until it's sent).
func TestPageTheSameQuestionAgainIsAskedAgain(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	for i := 1; i <= 2; i++ {
		b.popUp()
		b.typeText("Why?")
		b.click("#ds-send")
		b.until("it landed", popTitle+`.includes("closed")`)
		if got := askedSoon(t, e, i); len(got) != i {
			t.Fatalf("asked %q", got)
		}
	}
}

package server

import (
	"strings"
	"testing"
	"time"
)

// A typed question sending (slow to land); closed and reopened (its box is
// empty: the question is on its way), recorded with "Send when I stop",
// and stopped (or Send, or closed) before the send lands: asked once.
func TestPageAQuestionOnItsWayIsntAskedAgain(t *testing.T) {
	for _, how := range []string{"stop", "send", "close"} {
		t.Run(how, func(t *testing.T) {
			e, b := z7Dictating(t, z7Words)
			b.slowly("/act", 5000)
			b.popUp()
			b.typeText("Is it ok?")
			b.click("#ds-send")
			b.until("it's on its way", `window.came`)
			b.key("Escape")
			b.popUp()
			t.Logf("reopened: %s", b.js(z7State))
			b.js(`{ const auto = document.querySelector("#ds-auto"); if (!auto.checked) auto.click(); }`)
			b.click("#ds-rec")
			b.until("it records", recording)
			time.Sleep(700 * time.Millisecond)
			switch how {
			case "stop":
				b.click("#ds-rec")
			case "send":
				b.click("#ds-send")
			case "close":
				b.key("Escape")
			}
			b.until("closed", popTitle+`.includes("closed")`)
			t.Logf("closed before landing: %s", b.js(z7State))
			b.until("the send landed", `window.said.some((s) => s.startsWith("Asked"))`)
			got := askedSoon(t, e, 2)
			n := 0
			for _, g := range got {
				n += strings.Count(g, "Is it ok?")
			}
			t.Logf("asked %q dicts %v", got, z7Dicts(t, e))
			if n != 1 {
				t.Errorf("DUP: 'Is it ok?' asked %d times: %q", n, got)
			}
		})
	}
}

// Send when I stop, slow storage; you keep typing (a word every 400 ms
// for 9 s) while the stopped recording is being kept: everything typed
// while the pop-up was still open goes.
func TestPageTypingOnWhileItsKept(t *testing.T) {
	e, b := z7Dictating(t, z7Words)
	b.record(false)
	b.slowStorage(1200)
	b.js(keepingHeld)
	b.js(popText + `.focus()`)
	b.typeText("first")
	b.click("#ds-rec")
	b.until("it's being kept", `window.keeping`)
	var inBox []string
	for i := 0; i < 22; i++ {
		w := " w" + string(rune('a'+i))
		if strings.Contains(b.js(popTitle), "closed") {
			break
		}
		b.typeText(w)
		if !strings.Contains(b.js(popTitle), "closed") {
			inBox = append(inBox, strings.TrimSpace(w))
		}
		time.Sleep(400 * time.Millisecond)
	}
	b.until("it's sent", popTitle+`.includes("closed")`)
	got := askedSoon(t, e, 1)
	t.Logf("typed while open %v; asked %q", inBox, got)
	all := strings.Join(got, " ")
	for _, w := range inBox {
		if !strings.Contains(all, w) {
			t.Errorf("LOST %q typed while the pop-up was open: asked %q", w, got)
		}
	}
}

// A typed question that doesn't get there, after you've closed the pop-up
// and opened it again: it comes back to the box, to send again.
func TestPageAQuestionThatDoesntGetThereComesBack(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/act") ? new Promise((ok) => setTimeout(() => ok(new Response(JSON.stringify({ error: "nope" }), { status: 500 })), 1500)) : f(u, o); } 1`)
	b.popUp()
	b.typeText("Is it ok?")
	b.click("#ds-send")
	b.key("Escape")
	b.popUp()
	if v := b.js(popText + `.value`); v != "" {
		t.Fatalf("reopened while it's on its way, the box says %q", v)
	}
	b.until("it's back", popText+`.value === "Is it ok?"`)
	b.key("Escape")
	b.popUp()
	if v := b.js(popText + `.value`); v != "Is it ok?" {
		t.Errorf("opened again after it failed, the box says %q", v)
	}
	// Closed while it fails: it's there when you open it again.
	b.click("#ds-send")
	b.key("Escape")
	time.Sleep(2500 * time.Millisecond)
	b.popUp()
	if v := b.js(popText + `.value`); v != "Is it ok?" {
		t.Errorf("failed while closed, the box says %q", v)
	}
}

// Review round 13: a question that doesn't get there, after you reopened
// the pop-up and typed or recorded there, comes back ahead of that.
func TestPageAQuestionThatDoesntGetThereWithSomethingAfterIt(t *testing.T) {
	for _, how := range []string{"typed", "recorded"} {
		t.Run(how, func(t *testing.T) {
			e, b := z7Dictating(t, z7Words)
			b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/act") ? new Promise((ok) => setTimeout(() => ok(new Response(JSON.stringify({ error: "nope" }), { status: 500 })), 2500)) : f(u, o); } 1`)
			b.popUp()
			b.typeText("Is it ok?")
			b.click("#ds-send")
			b.key("Escape")
			b.popUp()
			if how == "typed" {
				b.typeText("Also this")
				b.until("it's back", popText+`.value === "Is it ok?\n\nAlso this"`)
				b.key("Escape")
				b.popUp()
				if v := b.js(popText + `.value`); v != "Is it ok?\n\nAlso this" {
					t.Errorf("opened again, the box says %q", v)
				}
				return
			}
			b.js(`{ const auto = document.querySelector("#ds-auto"); if (!auto.checked) auto.click(); }`)
			b.click("#ds-rec")
			b.until("it records", recording)
			b.until("it's back", popText+`.value === "Is it ok?"`)
			b.click("#ds-rec")
			b.until("closed", popTitle+`.includes("closed")`)
			got := askedSoon(t, e, 1)
			if len(got) != 1 || !strings.HasPrefix(got[0], "Is it ok?") || !strings.Contains(got[0], "DELETE THE OLD RUNS") {
				t.Errorf("asked %q", got)
			}
		})
	}
}

// Review round 13: when the question lands, a pop-up you reopened and typed
// in stays open with what you typed.
func TestPageAQuestionLandingLeavesWhatYouTyped(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.slowly("/act", 2500)
	b.popUp()
	b.typeText("Is it ok?")
	b.click("#ds-send")
	b.key("Escape")
	b.popUp()
	b.typeText("Also this")
	b.until("the send landed", `window.said.some((s) => s.startsWith("Asked"))`)
	time.Sleep(300 * time.Millisecond)
	if open, v := b.js(popTitle+`.includes("closed") ? "closed" : "open"`), b.js(popText+`.value`); open != "open" || v != "Also this" {
		t.Errorf("the pop-up is %s, its box %q", open, v)
	}
}

package server

import (
	"strings"
	"testing"
)

// Review round 14, P6: question A fails while B, asked in the reopened pop-up, is still being
// sent; B lands. Is A kept?
func TestPageAQuestionFailsWhileAnotherIsSentAndLands(t *testing.T) {
	_, b := z7Dictating(t, z7Words)
	b.js(`{ const f = window.fetch; let n = 0; window.fetch = (u, o) => { if (String(u).includes("/act")) { if (n++ === 0) return new Promise((ok) => setTimeout(() => ok(new Response(JSON.stringify({ error: "nope" }), { status: 500 })), 2500)); return new Promise((ok) => setTimeout(() => ok(f(u, o)), 5000)); } return f(u, o); }; } 1`)
	b.popUp()
	b.typeText("Question A")
	b.click("#ds-send")
	b.key("Escape")
	b.popUp()
	b.typeText("Question B")
	b.click("#ds-send")
	b.until("B landed, closed", popTitle+`.includes("closed")`)
	b.popUp()
	box := b.js(popText + `.value`)
	t.Logf("opened again: %s", b.js(z7State))
	if !strings.Contains(box, "Question A") {
		t.Errorf("LOST: the box says %q", box)
	}
}

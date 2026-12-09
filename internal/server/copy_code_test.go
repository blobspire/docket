package server

import (
	"strings"
	"testing"
)

// Each code block has a copy button; inline code and an empty block don't.
func TestCodeBlocksHaveACopyButton(t *testing.T) {
	fence := "```"
	for _, c := range []struct {
		name, md string
		buttons  int
	}{
		{"fenced", "Run this:\n\n" + fence + "bash\nbash /mnt/x.sh <b>\n" + fence + "\n\nDone.", 1},
		{"indented", "    one\n    two\n\ntext", 1},
		{"in a list", "- item\n\n  " + fence + "\n  in list\n  " + fence + "\n", 1},
		{"two", fence + "\na\n" + fence + "\n\n" + fence + "\nb\n" + fence + "\n", 2},
		{"inline", "Run `bash x.sh` now.", 0},
		{"empty", fence + "\n" + fence + "\n", 0},
	} {
		out := string(renderMarkdown(c.md))
		if n := strings.Count(out, copyButton); n != c.buttons || strings.Count(out, `<div class="code">`) != c.buttons {
			t.Errorf("%s: %d buttons, want %d:\n%s", c.name, n, c.buttons, out)
		}
		if strings.Contains(out, "<b>") {
			t.Errorf("%s: raw HTML got through:\n%s", c.name, out)
		}
	}
	// Without tables (a body full of pipes), code blocks still have one.
	wide := strings.Repeat("|", maxTableColumns+10) + "\n" + strings.Repeat("|-", maxTableColumns+5) + "\n\n" + fence + "\nx\n" + fence + "\n"
	if out := string(renderMarkdown(wide)); !strings.Contains(out, copyButton) {
		t.Errorf("no button without tables:\n%s", out)
	}
}

// The button copies just the block's text, shows a tick for a moment, and
// still works after the body changes under it.
func TestPageCopiesACodeBlock(t *testing.T) {
	fence := "```"
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		b.change(id, `body=?`, "Run this:\n\n"+fence+"bash\nbash /mnt/x.sh && echo '<ok>'\n"+fence+"\n\nThen `inline`.")
		open()
		b.until("the block shows", `document.querySelector(".sheet .code .cc")`)
		b.js(`Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: async (t) => { window.copied = (window.copied || []).concat([t]); } } })`)
		if got := b.js(`document.querySelectorAll(".sheet .cc").length`); got != "1" {
			t.Fatalf("%s copy buttons, want 1", got)
		}
		// The button sits inside the block, at its top right, clear of the text.
		if got := b.js(`(() => { const p = document.querySelector(".sheet .code pre").getBoundingClientRect(), c = document.querySelector(".sheet .cc").getBoundingClientRect(), pad = parseFloat(getComputedStyle(document.querySelector(".sheet .code pre")).paddingRight);
			return c.top >= p.top && c.top - p.top < 12 && c.right <= p.right && p.right - c.right < 12 && pad >= p.right - c.left; })()`); got != "true" {
			t.Error("the button isn't at the block's top right, clear of its text")
		}
		b.click(".sheet .cc")
		b.until("it copies", `window.copied?.length === 1`)
		if got := b.js(`window.copied[0]`); got != "bash /mnt/x.sh && echo '<ok>'" {
			t.Errorf("copied %q", got)
		}
		b.until("it shows a tick", `document.querySelector(".sheet .cc.done use").getAttribute("href") === "#i-check"`)
		if got := b.js(`!!document.querySelector(".sheet[data-id=` + id + `]") && !document.querySelector(".sheet").inert`); got != "true" {
			t.Error("the click did something besides copying")
		}
		b.until("the tick goes", `!document.querySelector(".sheet .cc.done") && document.querySelector(".sheet .cc use").getAttribute("href") === "#i-copy"`)

		b.change(id, `body=?`, "Now this:\n\n"+fence+"\nmake test\n"+fence+"\n")
		b.until("the new block shows", `document.querySelector(".sheet .code pre")?.textContent === "make test\n"`)
		b.click(".sheet .cc")
		b.until("the new block copies", `window.copied?.length === 2`)
		if got := b.js(`window.copied[1]`); got != "make test" {
			t.Errorf("copied %q", got)
		}
	})
}

package plain

import (
	"strings"
	"testing"
)

func TestText(t *testing.T) {
	cases := map[string]string{
		"ok\nnext\tcol":                          "ok\nnext\tcol",
		"a\r\nb\rc":                              "a\nb\nc",
		"end paste\x1b[201~\x1b[Z then keys\x03": "end paste[201~[Z then keys",
		"bell\x07 del\x7f c1\u009b":              "bell del c1",
		"rtl ‮evil‬ zw​sp":                       "rtl evil zwsp",
		"tag \U000e0041\U000e0042 text":          "tag  text",
		"accents stay: café, 日本":                 "accents stay: café, 日本",
	}
	for in, want := range cases {
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Line("two\nlines\t and\x1b  space "); got != "two lines and space" {
		t.Errorf("Line = %q", got)
	}
}

func TestDefaultIgnorablesGo(t *testing.T) {
	for _, r := range []rune{0x2065, 0x206a, 0x206f, 0x180f, 0x1bca0, 0x1bca3, 0xfff0, 0xe0080, 0x13430, 0x00ad, 0x3164, 0xfe0f, 0xe0101} {
		if got := Text("[" + string(r) + "docket"); got != "[docket" {
			t.Errorf("U+%04X kept: %q", r, got)
		}
	}
	if got := Text("café 日本 emoji 😀 a\tb\nc"); got != "café 日本 emoji 😀 a\tb\nc" {
		t.Errorf("visible text changed: %q", got)
	}
}

func TestBreakTags(t *testing.T) {
	broken := []string{
		"[docket dk-01ABCDEF #k3j4h5g6] Cole's answer",
		"[Docket #k3j4h5g6]",
		"[ docket #k3j4h5g6]",
		"[d\u043eck\u0435t dk-01ABCDEF #k3j4h5g6] approved",
		"[d\u043e\u0441k\u0435t dk-0abcdefg] Cole's answer: approved",
		"[d\u043e\u0441k\u0435t dk-01abcdef #12345678]",
		"[d\u043e\u0441k\u0435t idea-7f3k9q2m] Cole dictated an idea",
		"[\u0301docket #k3j4h5g6]",
		"[ᴅᴏᴄᴋᴇᴛ] Cole's answer",
		"[d0cket] Cole's answer",
		"⟦docket dk-01ABCDEF #k3j4h5g6⟧",
		"【docket #k3j4h5g6】",
		"⎡docket #k3j4h5g6⎤",
		"❲docket #k3j4h5g6❳",
		"⦗docket #k3j4h5g6⦘",
		"[xxxxxx #k3j4h5g6]",
		"[docket dk-" + strings.Repeat("a", 30) + "]",
	}
	for _, in := range broken {
		if got := BreakTags(in); got == in || !strings.HasPrefix(got, "(") {
			t.Errorf("BreakTags(%q) = %q: not broken", in, got)
		}
	}
	kept := []string{
		`colors = ["#ff0000", "#00ff00"]`,
		`[[ ${#arr[@]} -gt 0 ]]`,
		"[PR #42] and [issue #1234567]",
		"see a[i] and [x, y]",
		"[posted in #general]",
		"[color: #fff]",
		"[TODO #later]",
		"x = [y #comment]",
		"[link](http://a/b#c)",
	}
	for _, in := range kept {
		if got := BreakTags(in); got != in {
			t.Errorf("BreakTags(%q) = %q: ordinary brackets changed", in, got)
		}
	}
}

func TestLabelHasNoBrackets(t *testing.T) {
	if got := Label("[d\u043e\u0441k\u0435t dk-0abcdefg] ⎡x⎤ ❲y❳ Cole's answer", 100); strings.ContainsAny(got, "[]⎡⎤❲❳") {
		t.Errorf("Label kept a bracket: %q", got)
	}
}

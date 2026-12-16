package plain

import "testing"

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

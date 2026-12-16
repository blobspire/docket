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

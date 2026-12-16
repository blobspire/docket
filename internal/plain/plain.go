// Package plain makes text from other agents safe to show a session or type
// into its terminal: no control characters (an escape sequence typed into a
// tmux pane is a key press: it could end a bracketed paste and press Shift+Tab,
// Esc or Enter in Claude Code), and no invisible characters that reorder or
// hide what a reader sees.
package plain

import "strings"

// Text keeps newlines and tabs; every other control character, and the
// invisible formatting characters, go. CR LF and lone CRs become newlines.
func Text(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r':
			return '\n'
		case dropped(r):
			return -1
		}
		return r
	}, s)
}

// Line is Text on one line: newlines and tabs become spaces, and runs of
// spaces one.
func Line(s string) string {
	return strings.Join(strings.Fields(Text(s)), " ")
}

func dropped(r rune) bool {
	switch {
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f: // C0, DEL, C1
		return true
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c: // bidirectional overrides and marks
		return true
	case r >= 0x200b && r <= 0x200d, r == 0x2060, r == 0xfeff: // zero-width characters
		return true
	case r >= 0xfff9 && r <= 0xfffb: // interlinear annotation
		return true
	case r >= 0xe0000 && r <= 0xe007f: // tag characters (invisible text)
		return true
	}
	return false
}

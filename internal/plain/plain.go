// Package plain makes text from other agents safe to show a session or type
// into its terminal: no control characters (an escape sequence typed into a
// tmux pane is a key press: it could end a bracketed paste and press Shift+Tab,
// Esc or Enter in Claude Code), and no invisible characters that reorder or
// hide what a reader sees.
package plain

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Text keeps newlines and tabs; every other control character, and the
// invisible formatting characters, go. CR LF and lone CRs become newlines.
func Text(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r', r == 0x2028, r == 0x2029: // line and paragraph separators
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
	case r == 0x00ad, r == 0x034f, r == 0x061c, r == 0x180e, r >= 0x2061 && r <= 0x2064: // soft hyphen, joiners, invisible operators
		return true
	case r == 0x115f, r == 0x1160, r == 0x3164, r == 0xffa0, r == 0x17b4, r == 0x17b5, r == 0x2800: // blank fillers
		return true
	case r >= 0xfe00 && r <= 0xfe0f, r >= 0xe0100 && r <= 0xe01ef, r >= 0x180b && r <= 0x180d: // variation selectors (can carry hidden text)
		return true
	case r == 0x1d159, r >= 0x1d173 && r <= 0x1d17a: // invisible musical formatting
		return true
	case r >= 0xfff0 && r <= 0xfff8, r >= 0xe0080 && r <= 0xe0fff: // reserved invisible ranges
		return true
	}
	// Everything else Unicode calls formatting (Cf), ignorable by default or
	// a variation selector: invisible, so it can hide or split what a reader
	// (or a check for docket's tags) sees.
	return unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// Brackets that can open or close something that reads like a docket tag
// ("[docket #nonce]"): the ASCII ones (NFKC folds fullwidth into these) and
// look-alikes NFKC leaves alone.
const (
	opens  = `\[⟦【⁅〚〔⦋⦍⦏⟬⟮⸨〖〘`
	closes = `\]⟧】⁆〛〕⦌⦎⦐⟭⟯⸩〗〙`
)

var (
	// DocketTag is the start of a docket tag, in any case and spacing.
	DocketTag = regexp.MustCompile(`(?i)[` + opens + `](\s*docket)`)
	// TagLike is anything shaped like one, whatever letters spell "docket"
	// (look-alikes from other scripts survive NFKC): a bracket, a word, an
	// optional item id, and a #nonce (with a letter in it, unlike an issue
	// number) before the closing bracket.
	TagLike = regexp.MustCompile(`[` + opens + `](\s*[^\s` + opens + closes + `]{1,16}\s+(?:[^\s` + closes + `]{1,24}\s+)?#[0-9]{0,12}[A-Za-z][0-9A-Za-z]{0,12}\s*[` + closes + `])`)
)

// BreakTags turns the opening bracket of anything that could pass for a
// docket tag into "(", so text from an agent or another machine can't pose
// as docket's own. Ordinary brackets ("[PR #42]", `["#ff0000"]`) stay.
func BreakTags(t string) string {
	return TagLike.ReplaceAllString(DocketTag.ReplaceAllString(t, "($1"), "($1")
}

// Label is a name, folder, component or address from another machine as
// docket shows it: one line of visible characters, normalized (NFKC),
// clipped to n characters, its tags broken.
func Label(t string, n int) string {
	t = Line(norm.NFKC.String(t))
	if r := []rune(t); len(r) > n {
		t = string(r[:n]) + "…"
	}
	return BreakTags(t)
}

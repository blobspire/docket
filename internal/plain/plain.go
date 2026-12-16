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

// A docket tag is "[docket #nonce]" or "[docket dk-… #nonce]", and the
// lines docket writes start with one; an agent is told to look for them.
// Text from another agent or machine must never carry something an agent
// could take for one, however it is spelled: in any case, with letters from
// other scripts that look the same, with marks or invisible characters in
// between, or with another kind of bracket.

// isOpen and isClose report brackets: Unicode's opening and closing
// punctuation, and the bracket-like symbols outside it.
func isOpen(r rune) bool {
	return unicode.Is(unicode.Ps, r) || strings.ContainsRune("⎡⎢⎣⌈⌊⟨⦓⦕❨❪❬❮❰❲❴", r)
}

func isClose(r rune) bool {
	return unicode.Is(unicode.Pe, r) || strings.ContainsRune("⎤⎥⎦⌉⌋⟩⦔⦖❩❫❭❯❱❳❵", r)
}

// confusable maps letters that look like those of "docket", "dk-" and
// "idea-" (after lowercasing) to them.
var confusable = map[rune]rune{
	'ԁ': 'd', 'ɗ': 'd', 'ᴅ': 'd', 'ꓒ': 'd', 'ᑯ': 'd', 'đ': 'd', 'ď': 'd',
	'о': 'o', 'ο': 'o', 'օ': 'o', 'ᴏ': 'o', 'ⲟ': 'o', 'ø': 'o', '0': 'o', 'ӧ': 'o', 'σ': 'o',
	'с': 'c', 'ϲ': 'c', 'ᴄ': 'c', 'ⲥ': 'c', 'ꮯ': 'c', 'ç': 'c',
	'к': 'k', 'κ': 'k', 'ᴋ': 'k', 'ⲕ': 'k', 'ķ': 'k', 'ĸ': 'k',
	'е': 'e', 'ε': 'e', 'ҽ': 'e', 'ᴇ': 'e', '℮': 'e', 'ё': 'e', 'ɛ': 'e',
	'т': 't', 'τ': 't', 'ᴛ': 't', 'ţ': 't', 'ŧ': 't',
	'і': 'i', 'ι': 'i', 'ı': 'i', 'ɪ': 'i', '1': 'i', 'l': 'i',
	'а': 'a', 'α': 'a', 'ᴀ': 'a',
	'‐': '-', '‑': '-', '‒': '-', '–': '-', '—': '-', '−': '-', '﹣': '-', '－': '-',
}

// skeleton is text as it reads: compatibility forms folded (fullwidth,
// math letters), marks and invisible characters dropped, lowercased, and
// look-alike letters mapped to the ones they imitate.
func skeleton(t string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(t) {
		if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || dropped(r) {
			continue
		}
		r = unicode.ToLower(r)
		if m, ok := confusable[r]; ok {
			r = m
		}
		b.WriteRune(r)
	}
	return b.String()
}

var (
	// DocketTag is the start of a docket tag, in any case and spacing
	// (kept for tests and simple checks; BreakTags goes further).
	DocketTag = regexp.MustCompile(`(?i)\[(\s*docket)`)
	// tagWindow is what follows a bracket in something that could pass for
	// a tag (on its skeleton): "docket" first, an item or idea id, or a
	// #nonce just before the closing bracket.
	tagWindow = regexp.MustCompile(`^[^a-z0-9]*docket|(^|[^a-z0-9])(dk|idea)-[a-z0-9]|#[a-z0-9]{8}[^a-z0-9]*$`)
)

// BreakTags turns the opening bracket of anything that could pass for a
// docket tag into "(", so text from an agent or another machine can't pose
// as docket's own. Ordinary brackets ("[PR #42]", `["#ff0000"]`) stay.
func BreakTags(t string) string {
	rs := []rune(t)
	for i, r := range rs {
		if !isOpen(r) {
			continue
		}
		j := i + 1
		for j < len(rs) && j-i <= 48 && rs[j] != '\n' && !isClose(rs[j]) {
			j++
		}
		w := skeleton(string(rs[i+1 : j]))
		if j >= len(rs) || !isClose(rs[j]) {
			w = strings.TrimRight(w, "#") + " " // no closing bracket: no nonce shape
		}
		if tagWindow.MatchString(w) {
			rs[i] = '('
		}
	}
	return string(rs)
}

// Label is a name, folder or component from another machine as docket
// shows it: one line of visible characters, normalized (NFKC), clipped to n
// characters, with every bracket a parenthesis (a label never needs one, and
// then nothing in it can pass for a docket tag).
func Label(t string, n int) string {
	t = Line(norm.NFKC.String(t))
	if r := []rune(t); len(r) > n {
		t = string(r[:n]) + "…"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case isOpen(r):
			return '('
		case isClose(r):
			return ')'
		}
		return r
	}, t)
}

// Address is an address another machine sent (machine:name [ref]): one
// line, normalized, clipped, its tags broken but its brackets kept.
func Address(t string, n int) string {
	t = Line(norm.NFKC.String(t))
	if r := []rune(t); len(r) > n {
		t = string(r[:n]) + "…"
	}
	return BreakTags(t)
}

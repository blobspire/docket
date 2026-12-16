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
	"unicode/utf8"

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
// punctuation but parentheses and braces (no docket tag uses them, and code
// is full of them), angle brackets and quotes, and bracket-like symbols.
func isOpen(r rune) bool {
	return r != '(' && r != '{' && (unicode.Is(unicode.Ps, r) || strings.ContainsRune("<«‹⊏⌜⌞⎡⎢⎣⌈⌊⟨⦓⦕❨❪❬❮❰❲❴", r))
}

func isClose(r rune) bool {
	return r != ')' && r != '}' && (unicode.Is(unicode.Pe, r) || strings.ContainsRune(">»›⊐⌝⌟⎤⎥⎦⌉⌋⟩⦔⦖❩❫❭❯❱❳❵", r))
}

// confusable maps characters that look like the letters of "docket", "dk"
// and "idea" (after lowercasing) to them. Any other letter or digit outside
// ASCII counts as a look-alike of whatever it stands in for.
var confusable = map[rune]rune{
	'ԁ': 'd', 'ɗ': 'd', 'ᴅ': 'd', 'ꓒ': 'd', 'ᑯ': 'd', 'đ': 'd', 'ď': 'd',
	'о': 'o', 'ο': 'o', 'օ': 'o', 'ᴏ': 'o', 'ⲟ': 'o', 'ø': 'o', '0': 'o', 'ӧ': 'o', 'σ': 'o',
	'с': 'c', 'ϲ': 'c', 'ᴄ': 'c', 'ⲥ': 'c', 'ꮯ': 'c', 'ç': 'c',
	'к': 'k', 'κ': 'k', 'ᴋ': 'k', 'ⲕ': 'k', 'ķ': 'k', 'ĸ': 'k',
	'е': 'e', 'ε': 'e', 'ҽ': 'e', 'ᴇ': 'e', '℮': 'e', 'ё': 'e', 'ɛ': 'e', '3': 'e',
	'т': 't', 'τ': 't', 'ᴛ': 't', 'ţ': 't', 'ŧ': 't', '7': 't',
	'і': 'i', 'ι': 'i', 'ı': 'i', 'ɪ': 'i', '1': 'i', 'l': 'i',
	'а': 'a', 'α': 'a', 'ᴀ': 'a', '4': 'a',
}

// forms gives text as it reads, twice: base folds compatibility forms
// (fullwidth, math letters), drops marks and invisible characters,
// lowercases, turns any spacing into one space and any dash into "-"; skel
// also maps look-alike characters to the ASCII letters they imitate and any
// other letter or digit outside ASCII to "?".
func forms(t string) (base, skel string) {
	var b, k strings.Builder
	space := false
	for _, r := range norm.NFKD.String(t) {
		switch {
		case unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || dropped(r):
			continue
		case unicode.IsSpace(r):
			if !space {
				b.WriteByte(' ')
				k.WriteByte(' ')
			}
			space = true
			continue
		case unicode.Is(unicode.Pd, r) || strings.ContainsRune("˗−➖", r):
			r = '-'
		}
		space = false
		r = unicode.ToLower(r)
		b.WriteRune(r)
		if m, ok := confusable[r]; ok {
			r = m
		} else if r > unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			r = '?'
		}
		k.WriteRune(r)
	}
	return b.String(), k.String()
}

var (
	// DocketTag is the start of a docket tag, in any case and spacing
	// (kept for simple checks; BreakTags goes further).
	DocketTag = regexp.MustCompile(`(?i)\[(\s*docket)`)
	// tagID is an item or idea id, on a skeleton.
	tagID = regexp.MustCompile(`(^|[^a-z0-9?])([d?]k-[a-z0-9?]{6}|idea-[a-z0-9?]{8}([^a-z0-9?]|$))`)
	// tagNonce is "[word #nonce]" or "[word id #nonce]", on a base form.
	tagNonce = regexp.MustCompile(`^\pL+( \S+)? #([a-z0-9]{6,16}) ?$`)
)

// looksLikeTag reports what follows an opening bracket (from its first
// visible character to its closing bracket, or 64 characters) that could
// pass for a docket tag: a first word that reads as "docket", an item or
// idea id, or a word and a #nonce that closes the bracket.
func looksLikeTag(w string, closed bool) bool {
	base, skel := forms(w)
	if f, _ := utf8.DecodeRuneInString(skel); f == '?' || unicode.IsLetter(f) || unicode.IsDigit(f) {
		var word []byte
		for i := 0; i < len(skel) && len(word) < 6; i++ {
			if c := skel[i]; c == '?' || ('a' <= c && c <= 'z') || ('0' <= c && c <= '9') {
				word = append(word, c)
			} else if c >= utf8.RuneSelf {
				word = append(word, '?')
				_, n := utf8.DecodeRuneInString(skel[i:])
				i += n - 1
			}
		}
		// Its first six letters read "docket" if each is that letter or a
		// letter from another script (which may look like it).
		if len(word) == 6 && readsAsDocket(word) {
			return true
		}
	}
	if tagID.MatchString(skel) {
		return true
	}
	if m := tagNonce.FindStringSubmatch(strings.TrimSpace(base)); closed && m != nil {
		return strings.ContainsAny(m[2], "abcdefghijklmnopqrstuvwxyz") && strings.ContainsAny(m[2], "0123456789")
	}
	return false
}

func readsAsDocket(word []byte) bool {
	for i, c := range word {
		if c != "docket"[i] && c != '?' {
			return false
		}
	}
	return true
}

// BreakTags turns the opening bracket of anything that could pass for a
// docket tag into "(", so text from an agent or another machine can't pose
// as docket's own: in any case, in letters from other scripts that look the
// same, with marks, spacing or invisible characters in between, or with
// another kind of bracket. Ordinary brackets ("[PR #42]", `["#ff0000"]`,
// "[TODO #later]") stay.
func BreakTags(t string) string {
	rs := []rune(t)
	for i, r := range rs {
		if !isOpen(r) {
			continue
		}
		k := i + 1
		for k < len(rs) && (unicode.IsSpace(rs[k]) || dropped(rs[k])) {
			k++
		}
		if r == '<' && k > i+1 {
			continue // "a < b": a comparison, not a bracket
		}
		j := k
		for j < len(rs) && j-k < 64 && !isClose(rs[j]) {
			j++
		}
		if looksLikeTag(string(rs[k:j]), j < len(rs) && isClose(rs[j])) {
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

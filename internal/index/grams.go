package index

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

func cjk(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// grams derives the tokens for short (1–2 character) searches, which the
// trigram index can't serve: overlapping CJK bigrams, and Latin/digit
// words of 1–2 characters. Space separated, for a unicode61 FTS5 table.
func grams(s string) string {
	var out []string
	seen := map[string]bool{}
	add := func(t string) {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	var run []rune // current CJK run
	var word []rune
	flushRun := func() {
		for i := 0; i+1 < len(run); i++ {
			add(string(run[i : i+2]))
		}
		run = run[:0]
	}
	flushWord := func() {
		if n := len(word); n > 0 && n <= 2 {
			add(strings.ToLower(string(word)))
		}
		word = word[:0]
	}
	for _, r := range s {
		switch {
		case cjk(r):
			flushWord()
			run = append(run, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushRun()
			word = append(word, r)
		default:
			flushRun()
			flushWord()
		}
	}
	flushRun()
	flushWord()
	return strings.Join(out, " ")
}

// gramTerm returns the short-index token for a short search term, or ""
// if the term can't use it (e.g. a single CJK character, mixed scripts).
func gramTerm(s string) string {
	n := utf8.RuneCountInString(s)
	allCJK, allWord := true, true
	for _, r := range s {
		if !cjk(r) {
			allCJK = false
		}
		if !(unicode.IsLetter(r) || unicode.IsDigit(r)) || cjk(r) {
			allWord = false
		}
	}
	switch {
	case allCJK && n == 2:
		return s
	case allWord && n >= 1 && n <= 2:
		return strings.ToLower(s)
	}
	return ""
}

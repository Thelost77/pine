package ui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// FoldDiacritics removes the diacritics of text, so that a search for "lodz"
// finds "Łódź". It folds each rune on its own.
func FoldDiacritics(text string) string {
	var folded strings.Builder
	folded.Grow(len(text))
	for _, r := range text {
		switch {
		case r < utf8.RuneSelf:
			folded.WriteRune(r)
		// Unicode has no decomposition for these letters.
		case r == 'ł':
			folded.WriteByte('l')
		case r == 'Ł':
			folded.WriteByte('L')
		default:
			for _, part := range norm.NFD.String(string(r)) {
				if !unicode.Is(unicode.Mn, part) {
					folded.WriteRune(part)
				}
			}
		}
	}
	return folded.String()
}

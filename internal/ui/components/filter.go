package components

import (
	"github.com/Thelost77/pine/internal/ui"
	"github.com/charmbracelet/bubbles/list"
	"github.com/sahilm/fuzzy"
)

// UnicodeFilter matches list items without regard to diacritics while
// returning rune indexes for highlighting.
func UnicodeFilter(term string, targets []string) []list.Rank {
	matches := FuzzyFind(term, targets)
	ranks := make([]list.Rank, len(matches))
	for i, match := range matches {
		ranks[i] = list.Rank{
			Index:          match.Index,
			MatchedIndexes: foldedByteToRuneIndexes(targets[match.Index], match.MatchedIndexes),
		}
	}
	return ranks
}

// FuzzyFind matches targets without regard to diacritics. The matched indexes
// are byte indexes in the folded target.
func FuzzyFind(term string, targets []string) fuzzy.Matches {
	folded := make([]string, len(targets))
	for i, target := range targets {
		folded[i] = ui.FoldDiacritics(target)
	}
	return fuzzy.Find(ui.FoldDiacritics(term), folded)
}

// foldedByteToRuneIndexes converts byte indexes in the folded value to rune
// indexes in the value.
func foldedByteToRuneIndexes(value string, byteIndexes []int) []int {
	if len(byteIndexes) == 0 {
		return nil
	}

	runeByByte := make(map[int]int, len(value))
	foldedByte := 0
	for runeIndex, r := range []rune(value) {
		folded := ui.FoldDiacritics(string(r))
		for i := range folded {
			runeByByte[foldedByte+i] = runeIndex
		}
		foldedByte += len(folded)
	}

	indexes := make([]int, len(byteIndexes))
	for i, byteIndex := range byteIndexes {
		indexes[i] = runeByByte[byteIndex]
	}
	return indexes
}

package components

import (
	"maps"
	"slices"
	"testing"
)

func TestUnicodeFilterReturnsRuneIndexes(t *testing.T) {
	const title = "Sympatyczny trochę ciemny rock"

	ranks := UnicodeFilter("rock", []string{title})
	if len(ranks) != 1 {
		t.Fatalf("got %d matches, want 1", len(ranks))
	}

	matched := make([]rune, len(ranks[0].MatchedIndexes))
	titleRunes := []rune(title)
	for i, index := range ranks[0].MatchedIndexes {
		matched[i] = titleRunes[index]
	}
	if !slices.Equal(matched, []rune("rock")) {
		t.Fatalf("highlighted runes = %q, want %q; indexes = %v", string(matched), "rock", ranks[0].MatchedIndexes)
	}
}

func TestUnicodeFilterIgnoresDiacritics(t *testing.T) {
	const decomposed = "Z\u0307o\u0301łty Rower"
	targets := []string{"Mały Żółty Rower", "Czerwony Rower", "Zolty Rower", decomposed}

	for _, term := range []string{"zolty", "żółty"} {
		highlighted := map[int]string{}
		for _, rank := range UnicodeFilter(term, targets) {
			target := []rune(targets[rank.Index])
			for _, index := range rank.MatchedIndexes {
				highlighted[rank.Index] += string(target[index])
			}
		}
		want := map[int]string{0: "Żółty", 2: "Zolty", 3: "Zołty"}
		if !maps.Equal(highlighted, want) {
			t.Errorf("UnicodeFilter(%q) highlights %v, want %v", term, highlighted, want)
		}
	}
}

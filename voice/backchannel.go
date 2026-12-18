package voice

import (
	"strings"
	"unicode"
)

// DefaultBackchannels are the English and German words a listener says to
// show they follow, not to take the turn. CallOptions.Backchannels replaces
// them.
var DefaultBackchannels = []string{
	"mhm", "mhmm", "hm", "hmm", "mm", "mmhmm", "uhhuh", "aha", "ah", "oh", "ok", "okay",
	"yes", "yeah", "yep", "right", "sure", "cool", "nice",
	"ja", "jaja", "jo", "genau", "stimmt", "klar", "gut", "super", "achso", "ach",
}

// normalizeWord keeps a word's letters and digits, lower case: "Mm-hmm," is
// "mmhmm".
func normalizeWord(word string) string {
	return strings.Map(func(character rune) rune {
		if unicode.IsLetter(character) || unicode.IsDigit(character) {
			return unicode.ToLower(character)
		}
		return -1
	}, word)
}

// countWords counts the words of text that are not backchannels.
func countWords(text string, backchannels map[string]bool) int {
	count := 0
	for _, field := range strings.Fields(text) {
		word := normalizeWord(field)
		if word != "" && !backchannels[word] {
			count++
		}
	}
	return count
}

// countAllWords counts the words of text, backchannels included.
func countAllWords(text string) int {
	return countWords(text, nil)
}

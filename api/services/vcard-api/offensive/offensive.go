// Package offensive says whether a text holds a slur, a sexual insult or a threat.
// What another person wrote is marked with the answer at the moment it is handed
// to the one it reaches: nothing is refused, left out or stored. The words, and
// how to add one: words.go.
package offensive

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxBytes is the longest message of a lead: 2000 letters of any alphabet. Some
// other texts have no limit, and nobody may keep the server busy with them.
const maxBytes = 8000

// In says whether one of the texts has one of the words in it.
func In(texts ...string) bool {
	for _, t := range texts {
		text := fold(t[:min(len(t), maxBytes)])
		for i, word := range text {
			first, _ := utf8.DecodeRuneInString(word)
			for _, entry := range listed[first] {
				if startsWith(text[i:], entry) {
					return true
				}
			}
		}
	}
	return false
}

// listed has the words by their first letter: as fold writes them, and spelled
// letter by letter ("w o r d"). Both also as somebody writes them who has no
// Turkish keyboard.
var listed = func() map[rune][][]string {
	m := map[rune][][]string{}
	for _, w := range words {
		for _, w := range []string{w, strings.NewReplacer("ı", "i", "ş", "s").Replace(w)} {
			entry := fold(w)
			first, _ := utf8.DecodeRuneInString(entry[0])
			m[first] = append(m[first], entry, strings.Split(strings.Join(entry, ""), ""))
		}
	}
	return m
}()

func startsWith(text, entry []string) bool {
	if len(text) < len(entry) {
		return false
	}
	for i, word := range entry {
		if !same(text[i], word) {
			return false
		}
	}
	return true
}

// same says whether a word of a text is the listed one. A letter may stand more
// often than in the list, not less: "Niger" has one g too few for a slur.
func same(word, listed string) bool {
	last := ' '
	for _, r := range word {
		next, size := utf8.DecodeRuneInString(listed)
		if r == next {
			listed, last = listed[size:], r
		} else if r != last {
			return false
		}
	}
	return listed == ""
}

// fold gives the words of a text in small letters without accents. ı and ş stay:
// in Turkish "şık" is elegant, "sık" is often, and the same with i and s is neither.
func fold(text string) []string {
	return strings.Fields(strings.Map(func(r rune) rune {
		r = unicode.ToLower(r)
		if p, ok := plain[r]; ok {
			return p
		}
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			return r
		case unicode.In(r, unicode.Mn, unicode.Cf): // an accent of its own, or invisible
			return -1
		}
		return ' '
	}, text))
}

// plain is what fold writes for a letter with an accent, or for a digit that stands
// for a letter. -1 is nothing: "I'll" is "ill", and an Arabic word may be stretched.
var plain = func() map[rune]rune {
	m := map[rune]rune{'\'': -1, '’': -1, 'ـ': -1}
	for _, row := range []string{
		"aàáâãäåāăą", "cçćč", "eèéêëēėęě", "gğ", "i1ìíîïī", "lł", "nñńň", "o0òóôõöøōő", "rř", "sśš", "uùúûüūůű", "yýÿ", "zźżž",
		"её", "ий", "اأإآ", "هة", "يىی", "كک",
	} {
		to, _ := utf8.DecodeRuneInString(row)
		for _, r := range row {
			m[r] = to
		}
	}
	return m
}()

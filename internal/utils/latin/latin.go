// Package latin spells the Latin letters Unicode decomposition leaves whole
// the way a release name, a tracker or a person at a keyboard types them:
// "Cœur" is uploaded and searched as "Coeur", "Kælan Mikla" as "Kaelan
// Mikla" and "Mgła" as "Mgla". NFD splits "é" into "e" and a mark, which every
// folder then drops; these letters have no decomposition at all, so each
// folder spells them through this one table or compares "cœur" to "coeur" as
// two words.
//
// web/app/lib/text.ts (LATIN_SPELLINGS) is the SPA's copy and must stay equal
// to it.
package latin

import "strings"

// spellings holds lowercase letters only: every caller lowercases first.
var spellings = map[rune]string{
	'æ': "ae", 'œ': "oe", 'ø': "o", 'ð': "d", 'đ': "d", 'þ': "th",
	'ł': "l", 'ß': "ss", 'ı': "i",
}

var replacer = func() *strings.Replacer {
	pairs := make([]string, 0, 2*len(spellings))
	for r, s := range spellings {
		pairs = append(pairs, string(r), s)
	}
	return strings.NewReplacer(pairs...)
}()

// Spelling is how a lowercase letter is typed in ASCII, and whether it is one
// of the letters decomposition leaves whole.
func Spelling(r rune) (string, bool) {
	s, ok := spellings[r]
	return s, ok
}

// Spell rewrites every such letter of an already lowercased s.
func Spell(s string) string { return replacer.Replace(s) }

// Search keys are folded so "amelie" matches "Amélie" and "moi quand je me
// reincarne en slime" matches "Moi, quand je me réincarne en Slime": NFD
// splits accented characters into base + combining mark to drop the marks,
// the letters it leaves whole are spelled out ("cœur" is "coeur"), then every
// run of punctuation or whitespace collapses to a single space.
//
// Punctuation becomes a space rather than vanishing: a separator the user typed
// as a space has to line up with one the title spells with a hyphen, so "spider
// man" finds "Spider-Man" while "spiderman" — which is not how either is
// written — does not.
export function fold(s: string): string {
	return spellLatin(s.normalize("NFD").replace(/\p{Diacritic}/gu, "").toLowerCase())
		.replace(/[^\p{L}\p{N}]+/gu, " ")
		.trim();
}

// The Latin letters NFD leaves whole, spelled the way they are typed: "coeur"
// finds "Cœur", "kaelan" finds "Kælan". internal/utils/latin holds the
// server's copy, which this must equal: the server folds a query the same way.
export const LATIN_SPELLINGS: Readonly<Record<string, string>> = {
	æ: "ae",
	œ: "oe",
	ø: "o",
	ð: "d",
	đ: "d",
	þ: "th",
	ł: "l",
	ß: "ss",
	ı: "i",
};

const latinLetter = new RegExp(`[${Object.keys(LATIN_SPELLINGS).join("")}]`, "gu");

// spellLatin rewrites every such letter of an already lowercased s.
export function spellLatin(s: string): string {
	return s.replace(latinLetter, (c) => LATIN_SPELLINGS[c] ?? c);
}

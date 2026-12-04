package db

import (
	"database/sql/driver"
	"strings"
	"unicode"
	"unicode/utf8"

	entsql "entgo.io/ent/dialect/sql"
	"golang.org/x/text/unicode/norm"
	"modernc.org/sqlite"

	"github.com/datahearth/streamline/internal/utils/latin"
)

// foldText lowercases, strips diacritics and turns every run of punctuation or
// whitespace into a single space, mirroring the SPA's fold() in
// web/app/lib/text.ts so a title typed without accents or punctuation finds one
// that has them ("detective" → "Détective Conan", "moi quand je me reincarne en
// slime" → "Moi, quand je me réincarne en Slime"), and spells the letters
// decomposition leaves whole as they are typed ("coeur" → "Cœur").
//
// Punctuation becomes a space rather than vanishing: a separator the user typed
// as a space has to line up with one the title spells with a hyphen, so "spider
// man" finds "Spider-Man" while "spiderman" — which is not how either is
// written — does not.
func foldText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if s, ok := latin.Spelling(r); ok {
			b.WriteString(s)
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			continue
		}
		b.WriteRune(' ')
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// SQLite's LIKE folds ASCII case only, so accent folding has to happen inside
// the query. A Go callback per row costs nothing extra here: a leading-wildcard
// LIKE scans the column either way.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction(
		"fold", 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			s, _ := args[0].(string)
			return foldText(s), nil
		},
	)
	sqlite.MustRegisterDeterministicScalarFunction(
		"sort_letter", 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			s, _ := args[0].(string)
			return sortLetter(s), nil
		},
	)
}

// sortLetter files a name under its first letter with accents folded, a
// letter decomposition leaves whole under the one it is typed with ("Œuvre"
// under O), and anything that does not start with A–Z under "#". It looks at
// the raw first rune rather than foldText's output because
// web/app/lib/music-books.ts (sortLetter) does: "'Til Tuesday" must land in
// the same section on both.
func sortLetter(s string) string {
	first, _ := utf8.DecodeRuneInString(norm.NFD.String(s))
	if spelt, ok := latin.Spelling(unicode.ToLower(first)); ok {
		first = rune(spelt[0])
	}
	if u := unicode.ToUpper(first); u >= 'A' && u <= 'Z' {
		return string(u)
	}
	return "#"
}

// orderFold orders by col folded: SQLite compares bytes, which sorts every
// accented initial ("Évasion", "À la poursuite…") after the whole of Z.
func orderFold(col string, desc bool) func(*entsql.Selector) {
	return func(s *entsql.Selector) {
		expr := "fold(" + s.C(col) + ")"
		if desc {
			expr += " DESC"
		}
		s.OrderExpr(entsql.Expr(expr))
	}
}

// foldContains matches col against q with both sides accent- and case-folded.
// Like ent's own ContainsFold it does not escape LIKE wildcards.
func foldContains(s *entsql.Selector, col, q string) *entsql.Predicate {
	return entsql.ExprP("fold("+s.C(col)+") LIKE ?", "%"+foldText(q)+"%")
}

// aliasesColumn is the JSON string array of other names artists, albums and
// tracks all keep.
const aliasesColumn = "aliases"

// foldAliasContains matches q against each of the selected row's aliases as
// foldContains does. The names are read through json_each, since the stored
// JSON escapes characters ("&" is \u0026) a LIKE over its text would miss.
func foldAliasContains(s *entsql.Selector, q string) *entsql.Predicate {
	return entsql.ExprP(
		"EXISTS (SELECT 1 FROM json_each("+s.C(
			aliasesColumn,
		)+") WHERE fold(value) LIKE ?)",
		"%"+foldText(q)+"%",
	)
}

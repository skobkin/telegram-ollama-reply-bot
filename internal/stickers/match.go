package stickers

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
)

// MatchKind says how Match understood a query. It is safe to log: it carries
// nothing from the query.
type MatchKind string

const (
	// MatchNone: nothing in the catalog fits the query.
	MatchNone MatchKind = "none"
	// MatchExactID: the query is the id of an active sticker.
	MatchExactID MatchKind = "exact_id"
	// MatchClear: one sticker ranks above all others and fits the whole query.
	MatchClear MatchKind = "clear"
	// MatchChoice: a tie or a partial fit; the caller has to choose.
	MatchChoice MatchKind = "choice"
)

// MatchResult is the outcome of Match. Entry is set for MatchExactID and
// MatchClear, Candidates (best first) for MatchChoice.
type MatchResult struct {
	Kind       MatchKind
	Entry      Entry
	Candidates []Hit
}

// Match picks the one sticker a query means: an id (as written or
// case-folded), otherwise the top Search result, but only when no other result
// scores the same and it fits every word and emoji of the query. A score
// threshold would not do: filler words add up. A query shaped like an id (with
// "_") that names no sticker never picks by ranking.
func (x *Index) Match(query string, limit int) MatchResult {
	none := MatchResult{Kind: MatchNone}
	query = strings.TrimSpace(query)
	if x == nil || query == "" {
		return none
	}
	for _, id := range []string{query, cases.Fold().String(query)} {
		if entry, ok := x.Resolve(id); ok {
			return MatchResult{Kind: MatchExactID, Entry: entry}
		}
	}

	ranked := x.rank(query, nil)
	if len(ranked) == 0 {
		return none
	}
	unique := len(ranked) == 1 || ranked[0].score > ranked[1].score
	if top := x.items[ranked[0].pos]; unique && !strings.Contains(query, "_") && x.covers(top, query) {
		return MatchResult{Kind: MatchClear, Entry: top.entry}
	}

	return MatchResult{Kind: MatchChoice, Candidates: x.hits(ranked, limit)}
}

// covers reports whether it fits the whole query: every word is a tag, a word
// of a tag, an id token or a description word, and every emoji is the
// sticker's. A field is an emoji if it holds an emoji symbol or is the emoji of
// some sticker, so plain punctuation asks for nothing. A query with neither
// words nor emoji fits nothing.
func (x *Index) covers(it indexed, query string) bool {
	asked := false
	for _, field := range strings.Fields(cases.Fold().String(query)) {
		words := tokenList(field)
		if x.isEmoji(field) {
			asked = true
			if !emojiEquals(field, it.emoji) {
				return false
			}
			// The digit of a keycap emoji is not a word.
			if !strings.ContainsFunc(field, unicode.IsLetter) {
				continue
			}
		}
		for _, word := range words {
			asked = true
			if !it.hasWord(word) {
				return false
			}
		}
	}

	return asked
}

func (x *Index) isEmoji(field string) bool {
	if strings.ContainsFunc(field, func(r rune) bool {
		// Symbols, the emoji variation selector and the keycap mark.
		return unicode.Is(unicode.So, r) || r == '\uFE0F' || r == '\u20E3'
	}) {
		return true
	}

	return slices.ContainsFunc(x.items, func(it indexed) bool { return emojiEquals(field, it.emoji) })
}

func (it indexed) hasWord(word string) bool {
	for _, set := range []map[string]struct{}{it.tagsFold, it.tagWords, it.idTokens, it.descWords} {
		if _, ok := set[word]; ok {
			return true
		}
	}

	return false
}

// emojiEquals compares a query field with a sticker's emoji, also without
// surrounding punctuation ("😢!"). Some emoji are punctuation themselves, so
// the field as written is tried first.
func emojiEquals(field, emoji string) bool {
	return emoji != "" &&
		(normalizeEmoji(field) == emoji || normalizeEmoji(strings.TrimFunc(field, unicode.IsPunct)) == emoji)
}

package stickers

import (
	"slices"
	"strings"
	"unicode/utf8"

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

// idWrapping is the punctuation models put around an id.
const idWrapping = "`'\"«»“”‘’„.,!?:;()[]<>*"

// Match picks the one sticker a query means: an id, otherwise the top ranked
// result, but only when no other result scores the same and it covers the
// whole query (see covers). A score threshold would not do: filler words add
// up. A query shaped like an id (with "_") that names no sticker never picks by
// ranking. Unlike in Search, a part of a multi-word tag counts for nothing: it
// can say the opposite of the tag ("не люблю").
func (x *Index) Match(query string, limit int) MatchResult {
	none := MatchResult{Kind: MatchNone}
	query = strings.TrimSpace(query)
	if x == nil || query == "" {
		return none
	}
	q := x.parse(query)
	if entry, ok := x.resolveWritten(query, q); ok {
		return MatchResult{Kind: MatchExactID, Entry: entry}
	}

	ranked := x.rank(nil, q.matchScore)
	if len(ranked) == 0 {
		// What only Search finds (a part of a tag) is offered, never sent.
		if hits, _ := x.Search(query, nil, limit); len(hits) > 0 {
			return MatchResult{Kind: MatchChoice, Candidates: hits}
		}

		return none
	}
	unique := len(ranked) == 1 || ranked[0].score > ranked[1].score
	if top := x.items[ranked[0].pos]; unique && !strings.Contains(query, "_") && q.covers(top) {
		return MatchResult{Kind: MatchClear, Entry: top.entry}
	}

	return MatchResult{Kind: MatchChoice, Candidates: x.hits(ranked, limit)}
}

// resolveWritten resolves an id as a model may write it: in any letter case,
// wrapped in punctuation, or followed by an emoji. The last only for ids with
// "_", so that a mood with an emoji is not taken for an id.
func (x *Index) resolveWritten(query string, q parsedQuery) (Entry, bool) {
	forms := []string{query, strings.Trim(query, idWrapping)}
	if rest := strings.Trim(q.rest, idWrapping); len(q.emoji) > 0 && strings.Contains(rest, "_") {
		forms = append(forms, rest)
	}
	for _, form := range forms {
		for _, id := range []string{form, cases.Fold().String(form)} {
			if entry, ok := x.Resolve(id); ok {
				return entry, true
			}
		}
	}

	return Entry{}, false
}

// wholeTag reports whether the query holds every word of the tag.
func (q parsedQuery) wholeTag(tag []string) bool {
	return len(tag) > 0 && !slices.ContainsFunc(tag, func(word string) bool { return !slices.Contains(q.words, word) })
}

func (q parsedQuery) matchScore(it indexed) int {
	score := 0
	for _, tag := range it.tagTokens {
		if q.wholeTag(tag) {
			score += scoreTag
		}
	}
	if it.emoji != "" && slices.Contains(q.emoji, it.emoji) {
		score += scoreEmoji
	}
	for _, word := range q.words {
		if _, ok := it.idTokens[word]; ok {
			score += scoreIDToken
		}
		if _, ok := it.descWords[word]; ok {
			score += scoreWord
		}
	}

	return score
}

// negations are the words that turn a meaning around, written without
// apostrophes (see plainWords).
var negations = map[string]bool{
	"not": true, "no": true, "never": true, "dont": true, "doesnt": true, "isnt": true, "cant": true, "wont": true,
	"не": true, "нет": true, "ни": true, "никогда": true,
}

var apostrophes = strings.NewReplacer("'", "", "’", "", "‘", "", "ʼ", "")

// plainWords returns the case-folded words of s in order. Apostrophes go first,
// as the tokenizer would split "don't" into "don" and "t".
func plainWords(s string) []string {
	return tokenList(cases.Fold().String(apostrophes.Replace(s)))
}

// negationsIn returns the negation words of s.
func negationsIn(s string) []string {
	return slices.DeleteFunc(plainWords(s), func(word string) bool { return !negations[word] })
}

// unaskedNegation reports whether the sticker's id, description or a tag that
// shares a word with the query negates something the query does not: it may
// mean the opposite ("happy" and "not happy").
func (q parsedQuery) unaskedNegation(it indexed) bool {
	texts := []string{it.entry.SemanticID, it.entry.Description}
	for i, tag := range it.tagTokens {
		if slices.ContainsFunc(tag, func(word string) bool { return slices.Contains(q.words, word) }) {
			texts = append(texts, it.entry.Tags[i])
		}
	}
	asked := negationsIn(q.rest)

	return slices.ContainsFunc(texts, func(text string) bool {
		return slices.ContainsFunc(negationsIn(text), func(word string) bool { return !slices.Contains(asked, word) })
	})
}

// unansweredNegation reports whether the query negates a word that the
// sticker's id, description and tags do not negate the same way: the sticker's
// negation is then about something else ("not happy" and "do not worry" with
// the tag "happy").
func (q parsedQuery) unansweredNegation(it indexed) bool {
	texts := [][]string{plainWords(it.entry.SemanticID), plainWords(it.entry.Description)}
	for _, tag := range it.entry.Tags {
		texts = append(texts, plainWords(tag))
	}
	asked := plainWords(q.rest)
	for i := 0; i+1 < len(asked); i++ {
		negation, negated := asked[i], asked[i+1]
		// A repeated one ("no no") negates nothing.
		if !negations[negation] || negated == negation {
			continue
		}
		if !slices.ContainsFunc(texts, func(words []string) bool { return hasPair(words, negation, negated) }) {
			return true
		}
	}

	return false
}

// hasPair reports whether second directly follows first in words.
func hasPair(words []string, first, second string) bool {
	for i := 0; i+1 < len(words); i++ {
		if words[i] == first && words[i+1] == second {
			return true
		}
	}

	return false
}

// covers reports whether it is surely meant: every emoji is the sticker's,
// every word is in a whole tag, the id or the description, no word that rests on
// the id or the description is negated unasked or asked negated in vain (tags and
// emoji are labels that stand on their own), and the evidence is more than a single word of the description
// (one-letter words do not count). A query with neither words nor emoji covers
// nothing.
func (q parsedQuery) covers(it indexed) bool {
	if slices.ContainsFunc(q.emoji, func(emoji string) bool { return emoji != it.emoji }) {
		return false
	}
	strong := len(q.emoji) > 0
	tagged := map[string]struct{}{}
	for _, tag := range it.tagTokens {
		if q.wholeTag(tag) {
			strong = true
			for _, word := range tag {
				tagged[word] = struct{}{}
			}
		}
	}
	described, untagged := 0, false
	for _, word := range q.words {
		_, inTag := tagged[word]
		_, inID := it.idTokens[word]
		_, inDesc := it.descWords[word]
		if !inTag && !inID && !inDesc {
			return false
		}
		strong = strong || inID
		untagged = untagged || !inTag
		if inDesc && utf8.RuneCountInString(word) > 1 {
			described++
		}
	}

	return (strong || described >= 2) && (!untagged || (!q.unaskedNegation(it) && !q.unansweredNegation(it)))
}

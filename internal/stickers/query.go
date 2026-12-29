package stickers

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
)

// parsedQuery is a query split into what it asks for.
type parsedQuery struct {
	words []string // unique case-folded letter/digit runs outside emoji
	emoji []string // normalized
	rest  string   // the query without its emoji, as written
}

// parse splits emoji from words before any case folding, as some emoji are
// letters ("ℹ️") or have a lower case ("Ⓜ️"). A field that is the emoji of
// some sticker is one even without a symbol rune; an emoji glued to a word
// counts as both.
func (x *Index) parse(query string) parsedQuery {
	var q parsedQuery
	var rest strings.Builder
	for _, field := range strings.Fields(query) {
		if emoji, ok := x.knownEmoji(field); ok {
			q.emoji = append(q.emoji, emoji)

			continue
		}
		var run []rune
		flush := func() {
			if len(run) > 0 {
				// Each sign counts on its own: "🎉🎂" asks what "🎉 🎂" does.
				for _, sign := range emojiClusters(stripModifiers(string(run))) {
					q.emoji = append(q.emoji, normalizeEmoji(sign))
				}
				rest.WriteByte(' ')
				run = run[:0]
			}
		}
		runes := []rune(field)
		for i, r := range runes {
			if isEmojiRune(runes, i) || (len(run) > 0 && (r == zeroWidthJoiner || isEmojiTag(r))) {
				run = append(run, r)

				continue
			}
			flush()
			rest.WriteRune(r)
		}
		flush()
		rest.WriteByte(' ')
	}
	q.rest = strings.TrimSpace(rest.String())
	q.words = uniqueTokens(cases.Fold().String(q.rest))

	return q
}

// knownEmoji reports whether the field is the emoji of some sticker, also
// without surrounding punctuation ("😢!"). Some emoji are punctuation
// themselves, so the field as written is tried first.
func (x *Index) knownEmoji(field string) (string, bool) {
	for _, form := range []string{field, strings.TrimFunc(field, unicode.IsPunct)} {
		emoji := normalizeEmoji(form)
		if emoji != "" && slices.ContainsFunc(x.items, func(it indexed) bool { return it.emoji == emoji }) {
			return emoji, true
		}
	}

	return "", false
}

const (
	zeroWidthJoiner    = '\u200D'
	textSelector       = '\uFE0E'
	emojiSelector      = '\uFE0F'
	keycapMark         = '\u20E3'
	firstSkinTone      = '\U0001F3FB'
	lastSkinTone       = '\U0001F3FF'
	firstRegionalIndic = '\U0001F1E6'
	lastRegionalIndic  = '\U0001F1FF'
)

// isEmojiRune: symbols, skin tones, the emoji selector and keycap mark, and
// whatever those two turn into an emoji (the digit of "1️⃣").
func isEmojiRune(runes []rune, i int) bool {
	emojiMark := func(r rune) bool { return r == emojiSelector || r == keycapMark }

	return unicode.Is(unicode.So, runes[i]) || isSkinTone(runes[i]) || emojiMark(runes[i]) ||
		(i+1 < len(runes) && emojiMark(runes[i+1]))
}

func isSkinTone(r rune) bool { return r >= firstSkinTone && r <= lastSkinTone }

// isEmojiTag: the tag characters of subdivision flags.
func isEmojiTag(r rune) bool { return r >= '\U000E0020' && r <= '\U000E007F' }

func isRegionalIndicator(r rune) bool { return r >= firstRegionalIndic && r <= lastRegionalIndic }

// normalizeEmoji drops what does not change which sticker is meant: variation
// selectors ("❤" and "❤️"), skin tones, gender signs and repeats ("😂😂😂").
// Other joined sequences and flags stay distinct.
func normalizeEmoji(s string) string {
	s = stripModifiers(s)
	clusters := emojiClusters(s)
	for _, cluster := range clusters {
		if cluster != clusters[0] {
			return s
		}
	}
	if len(clusters) == 0 {
		return s
	}

	return clusters[0]
}

// stripModifiers drops variation selectors, skin tones and gender signs.
func stripModifiers(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == emojiSelector || r == textSelector || isSkinTone(r) {
			return -1
		}

		return r
	}, strings.TrimSpace(s))

	return strings.NewReplacer(string(zeroWidthJoiner)+"♀", "", string(zeroWidthJoiner)+"♂", "").Replace(s)
}

// emojiClusters splits an emoji string into what is read as one sign each.
func emojiClusters(s string) []string {
	var out []string
	var cluster []rune
	for _, r := range s {
		if n := len(cluster); n > 0 {
			joined := r == zeroWidthJoiner || cluster[n-1] == zeroWidthJoiner || r == keycapMark || isEmojiTag(r) ||
				(n == 1 && isRegionalIndicator(cluster[0]) && isRegionalIndicator(r))
			if !joined {
				out = append(out, string(cluster))
				cluster = cluster[:0]
			}
		}
		cluster = append(cluster, r)
	}
	if len(cluster) > 0 {
		out = append(out, string(cluster))
	}

	return out
}

package markdown

import (
	"regexp"
	"strings"
)

// remoteMediaMarkup matches, leftmost first, the exact tg:// forms that must
// stay as they are and then every opening of markup by which Rich Markdown
// embeds media from a URL. The exempt forms admit no character in their alt
// text that could start or end another construct (brackets, backslash, code
// span, HTML, formula, line break), so none of them can carry an embed through.
var remoteMediaMarkup = regexp.MustCompile(
	"!\\[[^\\[\\]\\\\`<>$/\r\n]*\\]\\(tg://(?:emoji\\?id=[0-9]+|time\\?unix=[0-9]+(?:&format=[A-Za-z]*)?)\\)" +
		"|<img src=\"tg://emoji\\?id=[0-9]+\"(?: alt=\"[^\"\\[\\]\\\\`<>$\r\n]*\")? ?/?>" +
		"|!\\\\*\\[" +
		"|<(?i:img|image|video|audio|tg-document)")

// zeroWidthSpace splits a markup opening without changing how text reads.
const zeroWidthSpace = "\u200b"

// NeutralizeRemoteMedia keeps Telegram from loading a URL the text's author
// chose: media blocks are fetched without a click (#226). It puts a
// zero-width space into "![" (a Markdown embed then reads as an ordinary
// link) and into the opening of every HTML tag with a src attribute, so the
// tag reads as text. Only the exact tg://emoji and tg://time forms are kept.
// Code is not exempt: a parser disagreeing about where a code block ends
// would reopen the hole. The function is idempotent.
func NeutralizeRemoteMedia(text string) string {
	return remoteMediaMarkup.ReplaceAllStringFunc(text, func(match string) string {
		// A complete match is an exempt form. A "www." alt is not: a parser
		// autolinking it could swallow the closing bracket.
		complete := strings.HasSuffix(match, ")") || strings.HasSuffix(match, ">")
		if complete && !strings.Contains(strings.ToLower(match), "www.") {
			return match
		}

		return match[:1] + zeroWidthSpace + match[1:]
	})
}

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
		"|<(?i:img|image|video|audio|tg-document|source)")

// zeroWidthSpace splits a markup opening without changing how text reads.
const zeroWidthSpace = "\u200b"

// NeutralizeRemoteMedia keeps Telegram from loading a URL the text's author
// chose: media blocks are fetched without a click (#226). It puts a
// zero-width space into "![" (a Markdown embed then reads as an ordinary
// link) and into the opening of every HTML tag with a src attribute, so the
// tag reads as text. Only the exact tg://emoji and tg://time forms are kept.
// Code is not exempt: a parser disagreeing about where a code block ends
// would reopen the hole.
//
// It also drops the characters the Bot API server deletes before the text is
// parsed, so that none of them can hide an opening. The result is meant for
// the wire only. The function is idempotent.
func NeutralizeRemoteMedia(text string) string {
	text = strings.Map(dropDeletedByTDLib, text)

	var out strings.Builder
	written := 0
	for _, loc := range remoteMediaMarkup.FindAllStringIndex(text, -1) {
		if !opensEmbed(text[loc[0]:loc[1]], text[loc[1]:]) {
			continue
		}
		out.WriteString(text[written : loc[0]+1])
		out.WriteString(zeroWidthSpace)
		written = loc[0] + 1
	}
	if written == 0 {
		return text
	}
	out.WriteString(text[written:])

	return out.String()
}

// dropDeletedByTDLib removes what clean_input_string deletes from the Rich
// Markdown source (TDLib, td/telegram/misc.cpp, at commit 61f2c63): "\r",
// U+2028 to U+202E, U+030A, U+0333 and U+033F. The other ASCII control
// characters become spaces there, which opens no markup, and U+200B is kept.
func dropDeletedByTDLib(r rune) rune {
	switch {
	case r == '\r', r >= '\u2028' && r <= '\u202e', r == '\u030a', r == '\u0333', r == '\u033f':
		return -1
	default:
		return r
	}
}

// opensEmbed reports whether a match of remoteMediaMarkup, followed by rest,
// has to be split.
func opensEmbed(match, rest string) bool {
	switch {
	case strings.HasSuffix(match, ")") || strings.HasSuffix(match, ">"):
		// An exempt form. A "www." alt is not one: a parser autolinking it
		// could swallow the closing bracket.
		return strings.Contains(strings.ToLower(match), "www.")
	case strings.HasPrefix(match, "!"):
		return true
	default:
		// A tag opening embeds only with attributes. Where the name goes on
		// or the tag closes at once ("List<Image>", "<video_id>") it is
		// ordinary code.
		return rest == "" || !continuesOrClosesTag(rest[0])
	}
}

func continuesOrClosesTag(c byte) bool {
	return c == '_' || c == '-' || c == '.' || c == '>' ||
		c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

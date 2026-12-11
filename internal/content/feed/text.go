package feed

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// PlainText renders text that may contain HTML (feed summaries often do, and
// escaped markup is common) as plain text: tags removed, entities decoded,
// script and style content dropped, whitespace collapsed. A positive
// maxRunes caps the result, ending with an ellipsis when it cut.
func PlainText(s string, maxRunes int) string {
	if s == "" {
		return ""
	}

	var out strings.Builder
	// Whitespace is collapsed while writing, so out only grows with visible
	// text and the early stop below measures what the result will hold:
	// indentation and empty tags must not use up the budget before the text.
	pendingSpace := false
	writeText := func(text []byte) {
		for len(text) > 0 {
			r, size := utf8.DecodeRune(text)
			if unicode.IsSpace(r) {
				pendingSpace = true
			} else {
				if pendingSpace && out.Len() > 0 {
					out.WriteByte(' ')
				}
				pendingSpace = false
				out.Write(text[:size])
			}
			text = text[size:]
		}
	}
	// Stop tokenizing once enough text is collected: a summary is capped
	// anyway and feeds can carry whole articles.
	enough := func() bool { return maxRunes > 0 && out.Len() > maxRunes*utf8.UTFMax }

	tokenizer := html.NewTokenizer(strings.NewReader(s))
	skipping := false // inside <script> or <style>
	for !enough() {
		tokenType := tokenizer.Next()
		if tokenType == html.ErrorToken {
			// EOF or malformed input: keep the text read so far.
			break
		}

		switch tokenType {
		case html.TextToken:
			if !skipping {
				writeText(tokenizer.Text())
			}
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			name, _ := tokenizer.TagName()
			if tag := string(name); tag == "script" || tag == "style" {
				skipping = tokenType == html.StartTagToken
			}
			// Tags separate words: "a<br>b" reads as "a b", not "ab".
			pendingSpace = true
		}
	}

	return finishPlainText(out.String(), maxRunes)
}

func finishPlainText(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}

	runes := []rune(s)
	if maxRunes == 1 {
		return string(runes[:1])
	}

	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

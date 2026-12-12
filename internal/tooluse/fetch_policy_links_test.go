package tooluse

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/state"
)

func TestKnownOnlyOpensWhatListRecentLinksOffers(t *testing.T) {
	scope := state.ConversationScope{ChatID: 1}

	for _, posted := range []string{
		"https://example.com/doc#part",
		"https://ru.wikipedia.org/wiki/Го",
		"HTTPS://Example.com:443",
		"(https://en.wikipedia.org/wiki/Go_(game))",
	} {
		f := newFetchFixture(nil)
		mustAppend(t, f.history, scope, state.Message{Text: posted})

		for _, offered := range ExtractHTTPURLs(posted) {
			if err := f.fetch(CallContext{Scope: scope}, adminconfig.URLFetchKnownOnly, offered); err != nil {
				t.Errorf("%q offered as %q: %v", posted, offered, err)
			}
		}
	}
}

func TestTextMentionsURLSeesThroughSurroundingMarks(t *testing.T) {
	t.Parallel()

	const link = "https://example.com/a"
	for _, text := range []string{
		"`" + link + "`", "*" + link + "*", link + "。", "（" + link + "）", "「" + link + "」", "—" + link, link + "—",
	} {
		if !textMentionsURL(text, link) {
			t.Errorf("%q: link not found", text)
		}
	}
}

// Only a few trailing characters can belong to the URL, however long the run of
// punctuation after it is; the bare link must still be found.
func TestTextMentionsURLBoundsTrailingPunctuation(t *testing.T) {
	t.Parallel()

	const link = "https://example.com/a"
	text := link + strings.Repeat(")", 4000)

	if !textMentionsURL(text, link) {
		t.Error("the link before a long run of brackets was not found")
	}
	if !textMentionsURL(text, link+strings.Repeat(")", maxLinkTail)) {
		t.Error("a short tail must still count as part of the URL")
	}
	if textMentionsURL(text, link+strings.Repeat(")", maxLinkTail+1)) {
		t.Error("the tail must be bounded")
	}
}

// The normalized form escapes a non-ASCII host; it must still name the same
// host when the fetcher parses it again.
func TestKnownOnlyKeepsNonASCIIHosts(t *testing.T) {
	const posted = "https://пример.рф/путь"
	scope := state.ConversationScope{ChatID: 1}
	f := newFetchFixture(nil)
	mustAppend(t, f.history, scope, state.Message{Text: posted})

	args, err := json.Marshal(map[string]string{"url": posted})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.runtime.fetchURLContent(t.Context(), CallContext{Scope: scope}, args); err != nil {
		t.Fatalf("fetch: %v", err)
	}

	fetched, err := url.Parse(f.extractor.urls[0])
	if err != nil {
		t.Fatalf("fetched URL does not parse: %v", err)
	}
	if fetched.Hostname() != "пример.рф" || fetched.Path != "/путь" {
		t.Fatalf("fetched %q: host %q path %q", f.extractor.urls[0], fetched.Hostname(), fetched.Path)
	}
}

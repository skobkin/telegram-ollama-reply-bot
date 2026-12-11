package bot

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/content/extractor"
	"telegram-ollama-reply-bot/internal/support/markdown"
)

// A malformed /summarize argument is user input, not a defect: url.Parse
// quotes the whole text in its error, so nothing may reach Sentry or the log
// and the user just gets the validation reply (#229).
func TestSummarizeMalformedURLIsNeitherReportedNorLogged(t *testing.T) {
	counter := bindSentryEventCounter(t)

	p := newPipelineTestBot(t, config.BotConfig{AdminIDs: []int64{7}}, &dmCatalogSpy{})
	var logs bytes.Buffer
	p.bot.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	stub := &stubExtractor{}
	p.bot.extractor = stub
	p.bot.sanitizer = markdown.NewTgMarkdownV2Sanitizer()

	p.deliver(t, pipelinePrivateUpdate(7, "/summarize http://[private-text"))

	if got := counter.events.Load(); got != 0 {
		t.Fatalf("a malformed /summarize argument produced %d Sentry event(s), want 0", got)
	}
	if got := p.api.lastSentText(); !strings.Contains(got, "URL is not valid.") {
		t.Fatalf("reply = %q, want the validation text", got)
	}
	if stub.callCount() != 0 {
		t.Fatalf("extractor called %d time(s) for an invalid URL", stub.callCount())
	}
	if strings.Contains(logs.String(), "private-text") {
		t.Fatalf("user-typed text leaked into the log: %s", logs.String())
	}
}

// An empty extraction logs the host only: the URL path and query can carry
// tokens or private values (#229).
func TestSummarizeEmptyArticleLogsHostOnly(t *testing.T) {
	bindSentryEventCounter(t)

	p := newPipelineTestBot(t, config.BotConfig{AdminIDs: []int64{7}}, summarizeModelStore())
	var logs bytes.Buffer
	p.bot.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	p.bot.extractor = &stubExtractor{article: extractor.Article{URL: "https://example.com/secret/path?token=hunter2"}}
	p.bot.sanitizer = markdown.NewTgMarkdownV2Sanitizer()

	p.deliver(t, pipelinePrivateUpdate(7, "/summarize https://example.com/secret/path?token=hunter2"))

	out := logs.String()
	if !strings.Contains(out, "article text is empty") || !strings.Contains(out, "url_host=example.com") {
		t.Fatalf("expected the empty-article warning with url_host, got: %s", out)
	}
	for _, leaked := range []string{"hunter2", "secret/path", "token="} {
		if strings.Contains(out, leaked) {
			t.Fatalf("log leaked %q: %s", leaked, out)
		}
	}
}

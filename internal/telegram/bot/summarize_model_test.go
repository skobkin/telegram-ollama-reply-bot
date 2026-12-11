package bot

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/content/extractor"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/support/markdown"
)

// summarizeModelStore is an admin store with a chat model selected, so the
// effective summarize model (which falls back to the chat model) is set.
func summarizeModelStore() *dmCatalogSpy {
	return &dmCatalogSpy{adminStoreStub: adminStoreStub{
		GlobalSettings: adminconfig.GlobalSettings{ChatModel: "chat-model"},
	}}
}

// noSummarizeModelStore leaves both the summarize and the chat model unset.
func noSummarizeModelStore() *dmCatalogSpy {
	return &dmCatalogSpy{}
}

func summarizeArticle() extractor.Article {
	return extractor.Article{Title: "T", Text: strings.Repeat("word ", 50), URL: "https://example.com/a"}
}

// With no summarize model selected, /summarize answers the no-model text
// before any page is downloaded (#233).
func TestSummarizeWithoutModelDoesNotFetch(t *testing.T) {
	p := newPipelineTestBot(t, config.BotConfig{AdminIDs: []int64{7}}, noSummarizeModelStore())
	stub := &stubExtractor{article: summarizeArticle()}
	p.bot.extractor = stub
	p.bot.sanitizer = markdown.NewTgMarkdownV2Sanitizer()
	p.bot.llm = summarizerFunc(func(context.Context) error {
		t.Fatal("the summarizer must not run without a model")

		return nil
	})

	p.deliver(t, pipelinePrivateUpdate(7, "/summarize https://example.com/a"))

	if got := stub.callCount(); got != 0 {
		t.Fatalf("extractor calls = %d, want 0", got)
	}
	if got := p.api.lastSentText(); got != noChatModelText {
		t.Fatalf("reply = %q, want the no-model text", got)
	}
}

// With a model selected the page is fetched as before.
func TestSummarizeWithModelFetches(t *testing.T) {
	p := newPipelineTestBot(t, config.BotConfig{AdminIDs: []int64{7}}, summarizeModelStore())
	stub := &stubExtractor{article: summarizeArticle()}
	p.bot.extractor = stub
	p.bot.sanitizer = markdown.NewTgMarkdownV2Sanitizer()
	p.bot.llm = summarizerFunc(func(context.Context) error { return nil })

	p.deliver(t, pipelinePrivateUpdate(7, "/summarize https://example.com/a"))

	if got := stub.callCount(); got != 1 {
		t.Fatalf("extractor calls = %d, want 1", got)
	}
}

// Without an admin service the model is unknowable up front: the request goes
// through and the late llm.ErrModelNotConfigured branch still answers.
func TestSummarizeWithoutAdminServiceKeepsLateModelCheck(t *testing.T) {
	p := newPipelineTestBot(t, config.BotConfig{AdminIDs: []int64{7}}, summarizeModelStore())
	p.bot.admin = nil
	stub := &stubExtractor{article: summarizeArticle()}
	p.bot.extractor = stub
	p.bot.sanitizer = markdown.NewTgMarkdownV2Sanitizer()
	p.bot.llm = summarizerFunc(func(context.Context) error { return llm.ErrModelNotConfigured })

	p.deliver(t, pipelinePrivateUpdate(7, "/summarize https://example.com/a"))

	if got := stub.callCount(); got != 1 {
		t.Fatalf("extractor calls = %d, want 1", got)
	}
	if got := p.api.lastSentText(); got != noChatModelText {
		t.Fatalf("reply = %q, want the no-model text", got)
	}
}

// When the effective settings cannot be read, the command fails fast with a
// generic error instead of downloading anything.
func TestSummarizeSettingsFailureDoesNotFetch(t *testing.T) {
	store := &failingGlobalStore{dmCatalogSpy: summarizeModelStore()}
	p := newPipelineTestBot(t, config.BotConfig{AdminIDs: []int64{7}}, store)
	stub := &stubExtractor{article: summarizeArticle()}
	p.bot.extractor = stub
	p.bot.sanitizer = markdown.NewTgMarkdownV2Sanitizer()
	p.bot.llm = summarizerFunc(func(context.Context) error { return nil })
	store.fail.Store(true)

	p.deliver(t, pipelinePrivateUpdate(7, "/summarize https://example.com/a"))

	if got := stub.callCount(); got != 0 {
		t.Fatalf("extractor calls = %d, want 0", got)
	}
	if got := p.api.lastSentText(); got != "Bot settings could not be read. Try again later." {
		t.Fatalf("reply = %q, want the settings error", got)
	}
}

var errStoreDown = errors.New("store down")

// failingGlobalStore fails global-settings reads once armed.
type failingGlobalStore struct {
	*dmCatalogSpy
	fail atomic.Bool
}

func (s *failingGlobalStore) GetGlobalSettings(ctx context.Context) (adminconfig.GlobalSettings, error) {
	if s.fail.Load() {
		return adminconfig.GlobalSettings{}, errStoreDown
	}

	return s.dmCatalogSpy.GetGlobalSettings(ctx)
}

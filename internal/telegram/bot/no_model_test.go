package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	tg "github.com/mymmrac/telego"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/content/extractor"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/support/markdown"
)

// A fresh deployment has no chat model until an admin picks one. The bot
// says so to whoever asked, and nothing of it is reported as a defect.

func TestExplicitTurnWithoutAChatModelSaysSo(t *testing.T) {
	counter := bindSentryEventCounter(t)
	p := newProactiveTestBot(t, func(s *adminStoreStub) {
		s.DefaultInteractivityMode = adminconfig.InteractivityMentionsReplies
		s.ChatModel = ""
	})
	p.llm.buildErr = llm.ErrModelNotConfigured

	p.deliver(t, proactiveMentionUpdate())
	waitFor(t, func() bool { return p.deliveredCount() >= 1 })

	if text := p.lastDeliveredText(); !strings.Contains(text, "No chat model is selected yet") {
		t.Fatalf("reply = %q", text)
	}
	if got := counter.events.Load(); got != 0 {
		t.Fatalf("a missing model produced %d Sentry event(s), want 0", got)
	}
}

func TestSummarizeWithoutAModelSaysSo(t *testing.T) {
	counter := bindSentryEventCounter(t)
	p := newPipelineTestBot(t, config.BotConfig{AdminIDs: []int64{7}}, &dmCatalogSpy{})
	p.bot.extractor = &stubExtractor{article: extractor.Article{Title: "T", Text: strings.Repeat("word ", 50), URL: "https://example.com/a"}}
	p.bot.sanitizer = markdown.NewTgMarkdownV2Sanitizer()
	p.bot.llm = summarizerFunc(func(context.Context) error { return llm.ErrModelNotConfigured })

	if err := p.bh.BaseGroup().HandleUpdate(context.Background(), p.bot.api, pipelinePrivateUpdate(7, "/summarize https://example.com/a")); err != nil {
		t.Fatalf("HandleUpdate: %v", err)
	}

	if text := p.api.lastSentText(); !strings.Contains(text, "No chat model is selected yet") {
		t.Fatalf("reply = %q", text)
	}
	if got := counter.events.Load(); got != 0 {
		t.Fatalf("a missing model produced %d Sentry event(s), want 0", got)
	}
}

func TestAutoSummaryWithoutAModelSkips(t *testing.T) {
	extractorStub := &stubExtractor{article: extractor.Article{Text: strings.Repeat("word ", 300), URL: "https://example.com/article"}}
	summarizer := &stubSummarizer{reply: "summary"}
	history := &autoSummaryHistorySpy{}
	p := newAutoSummaryPipelineBot(t, extractorStub, summarizer, history)
	store := newAutoSummaryAdminStore(true)
	store.ChatModel = ""
	p.bot.admin = adminconfig.NewService(store, nil, nil)

	p.deliver(t, pipelineGroupUpdate(2, "check this https://example.com/article"))

	time.Sleep(200 * time.Millisecond)
	if extractorStub.callCount() != 0 || summarizer.callCount() != 0 || len(p.api.richTexts()) != 0 {
		t.Fatalf("no summary may be attempted without a model: extractor=%d summarizer=%d", extractorStub.callCount(), summarizer.callCount())
	}
}

func TestHistoryCompactionWithoutAModelIsQuiet(t *testing.T) {
	counter := bindSentryEventCounter(t)
	store := memory.New(memory.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil))).Conversations()
	testBot := &Bot{
		ctx:     context.Background(),
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		history: store,
		stats:   statistics.NewCollector(statistics.Config{}),
		llm:     summarizerFunc(func(context.Context) error { return llm.ErrModelNotConfigured }),
	}

	scope := state.ConversationScope{ChatID: 100500}
	for i := 0; i < 21; i++ {
		mustAppend(t, store, scope, state.Message{Text: fmt.Sprintf("filler message number %d", i), FromID: 1, MessageID: 100 + i})
	}

	message := tg.Message{MessageID: 120, Chat: tg.Chat{ID: 100500, Type: tg.ChatTypePrivate}}
	testBot.maybeSummarizeHistory(context.Background(), message, false, historyRuntime(15, 5), llmcontext.ImageRecognition{})

	if got := counter.events.Load(); got != 0 {
		t.Fatalf("a missing model produced %d Sentry event(s), want 0", got)
	}
	if snapshot := mustSnapshot(t, store, scope); snapshot.EarlierSummary != "" || len(snapshot.Messages) != 21 {
		t.Fatalf("history must stay as it was: summary %q, %d messages", snapshot.EarlierSummary, len(snapshot.Messages))
	}
}

func TestImageDescriptionWithoutAModelIsQuiet(t *testing.T) {
	counter := bindSentryEventCounter(t)
	b, describer, _, _ := newImageTestBot(t, jpegTestBody)
	b.imageRecognition = ImageRecognitionSettings{MaxImageBytes: 1 << 20}
	b.imageCache = &mapImageCache{entries: map[string]string{}}
	describer.describeErr = errors.Join(llm.ErrModelNotConfigured)

	msg := &state.Message{HasImage: true, ImageMeta: &state.ImageMeta{FileID: "f", FileSize: 10}}
	b.ensureMessageImageDescription(context.Background(), msg, llmcontext.ImageRecognition{Enabled: true, Recognizer: adminconfig.RecognizerOpenAICompat})

	if got := counter.events.Load(); got != 0 {
		t.Fatalf("a missing model produced %d Sentry event(s), want 0", got)
	}
	if msg.Image != "" {
		t.Fatalf("no description expected, got %q", msg.Image)
	}
}

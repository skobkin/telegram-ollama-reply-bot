package bot

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/tooluse"

	tg "github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

// Tests of #226: nothing the bot sends may make Telegram request a URL the
// model wrote without a click.

const (
	embedText   = "look ![x](https://evil.example/p?d=1) here"
	neutralText = "look !\u200b[x](https://evil.example/p?d=1) here"
)

func assertNoLinkPreview(t *testing.T, body map[string]any) {
	t.Helper()

	options, _ := body["link_preview_options"].(map[string]any)
	if options["is_disabled"] != true {
		t.Fatalf("link previews must be disabled: %v", body)
	}
}

func richMarkdownOf(request capturedRequest) string {
	rich, _ := request.body["rich_message"].(map[string]any)
	text, _ := rich["markdown"].(string)

	return text
}

func TestSendRichMarkdownReply_NeutralizesRemoteMedia(t *testing.T) {
	var requests []capturedRequest
	var mu sync.Mutex
	b := newRichTestBot(t, &requests, &mu, false, false)

	// The suffix is the bot's own and is sent as written.
	suffix := "\n\n[src](https://example.com/![a])"
	_, err := b.sendRichMarkdownReplyWithSuffix(context.Background(), tg.Message{Chat: tg.Chat{ID: 100}}, embedText, suffix)
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if got := richMarkdownOf(requests[0]); got != neutralText+suffix {
		t.Fatalf("wire text = %q", got)
	}
}

// The inserted characters count against the length limit: neutralization runs
// before cropping.
func TestSendRichMarkdownReply_CropsAfterNeutralizing(t *testing.T) {
	var requests []capturedRequest
	var mu sync.Mutex
	b := newRichTestBot(t, &requests, &mu, false, false)
	message := tg.Message{Chat: tg.Chat{ID: 100}}
	text := strings.Repeat("![a](https://h) ", RichMessageCharLimit/16)

	if _, err := b.sendRichMarkdownReply(context.Background(), message, text); err != nil {
		t.Fatalf("send: %v", err)
	}
	if _, err := b.sendReplyWithToolHistory(context.Background(), message, text, nil, adminconfig.PreviewModeTools); err != nil {
		t.Fatalf("send with history: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, request := range requests {
		got := richMarkdownOf(request)
		if length := len([]rune(got)); length > RichMessageCharLimit {
			t.Fatalf("wire text has %d runes", length)
		}
		if strings.Contains(got, "![") {
			t.Fatalf("an embed reached the wire")
		}
	}
}

func TestSendReplyWithToolHistory_NeutralizesRemoteMedia(t *testing.T) {
	var requests []capturedRequest
	var mu sync.Mutex
	b := newRichTestBot(t, &requests, &mu, false, false)
	// An unknown tool's name is model-written too and may break out of its
	// code span.
	calls := []tooluse.ToolCallRecord{{Name: "x\n\n<img src=https://evil.example/q>", Visibility: tooluse.VisibilityStandard}}

	_, err := b.sendReplyWithToolHistory(context.Background(), tg.Message{Chat: tg.Chat{ID: 100}}, embedText, calls, adminconfig.PreviewModeTools)
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	got := richMarkdownOf(requests[0])
	if !strings.HasPrefix(got, neutralText+"\n\n<details>") || strings.Contains(got, "<img") {
		t.Fatalf("wire text = %q", got)
	}
}

// The MarkdownV2 fallback cannot embed media: it gets the raw text, without a
// link preview.
func TestRichFallback_SendsRawTextWithoutPreview(t *testing.T) {
	for name, send := range map[string]func(*Bot, tg.Message) error{
		"plain": func(b *Bot, message tg.Message) error {
			_, err := b.sendRichMarkdownReply(context.Background(), message, embedText)

			return err
		},
		"tool history": func(b *Bot, message tg.Message) error {
			_, err := b.sendReplyWithToolHistory(context.Background(), message, embedText, nil, adminconfig.PreviewModeTools)

			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			var requests []capturedRequest
			var mu sync.Mutex
			b := newRichTestBot(t, &requests, &mu, true, false)

			if err := send(b, tg.Message{Chat: tg.Chat{ID: 100}}); err != nil {
				t.Fatalf("send: %v", err)
			}

			mu.Lock()
			defer mu.Unlock()
			fallback := requests[len(requests)-1].body
			assertNoLinkPreview(t, fallback)
			if text, _ := fallback["text"].(string); strings.Contains(text, "\u200b") {
				t.Fatalf("fallback text was rewritten: %q", text)
			}
		})
	}
}

func TestSendMessageDefaultsToNoLinkPreview(t *testing.T) {
	var requests []capturedRequest
	var mu sync.Mutex
	b := newRichTestBot(t, &requests, &mu, false, false)

	params := tu.Message(tu.ID(100), "https://example.com")
	if _, err := b.sendMessage(context.Background(), params); err != nil {
		t.Fatalf("send: %v", err)
	}
	if params.LinkPreviewOptions != nil {
		t.Fatalf("the caller's parameters were changed: %+v", params.LinkPreviewOptions)
	}

	chosen := tu.Message(tu.ID(100), "https://example.com")
	chosen.LinkPreviewOptions = &tg.LinkPreviewOptions{PreferSmallMedia: true}
	if _, err := b.sendMessage(context.Background(), chosen); err != nil {
		t.Fatalf("send: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	assertNoLinkPreview(t, requests[0].body)
	options, _ := requests[1].body["link_preview_options"].(map[string]any)
	if options["prefer_small_media"] != true || options["is_disabled"] == true {
		t.Fatalf("the caller's options were replaced: %v", options)
	}
}

// History keeps the model's own text: the characters inserted for Telegram
// stay on the wire.
func TestNeutralizedReplyIsRecordedAsWritten(t *testing.T) {
	s := newScheduledTestBot(t, nil)
	s.llm.responses = []llm.Response{{Message: llm.TextMessage(llm.RoleAssistant, embedText)}}

	if _, err := s.run(t, "schedule"); err != nil {
		t.Fatalf("run: %v", err)
	}

	if got := s.lastDeliveredText(); !strings.Contains(got, neutralText) {
		t.Fatalf("delivered text = %q", got)
	}
	texts := s.historyTexts(t)
	if !slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, embedText) }) {
		t.Fatalf("history = %q", texts)
	}
	for _, text := range texts {
		if strings.Contains(text, "\u200b") {
			t.Fatalf("history holds the inserted character: %q", text)
		}
	}
}

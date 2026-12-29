package bot

import (
	"context"

	"telegram-ollama-reply-bot/internal/support/markdown"

	t "github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

// RichMessageCharLimit is the maximum length of a Telegram rich message in
// characters.
const RichMessageCharLimit = 32768

// buildRichMessageParams assembles sendRichMessage parameters for a markdown
// rich message replying to the given message. A message without an ID has
// nothing to reply to (a scheduled task's post): no reply parameters are set.
func buildRichMessageParams(chatID t.ChatID, message t.Message, markdownText string) *t.SendRichMessageParams {
	params := &t.SendRichMessageParams{
		ChatID:      chatID,
		RichMessage: tu.RichMessageMarkdown(markdownText),
	}
	if message.MessageID != 0 {
		params.ReplyParameters = &t.ReplyParameters{MessageID: message.MessageID}
	}
	if message.MessageThreadID != 0 {
		params.MessageThreadID = message.MessageThreadID
	}

	return params
}

// sendRichMarkdownReply sends raw markdown from the model as a Telegram rich
// message (GitHub Flavored Markdown rendering). Over-length text is cropped to
// RichMessageCharLimit. When the rich send fails, it falls back to the legacy
// MarkdownV2 pipeline; it returns an error only when that fails too. The
// returned message is Telegram's copy of the sent message (nil on error).
func (b *Bot) sendRichMarkdownReply(ctx context.Context, message t.Message, rawMarkdown string) (*t.Message, error) {
	return b.sendRichMarkdownReplyWithSuffix(ctx, message, rawMarkdown, "")
}

// sendRichMarkdownReplyWithSuffix sends raw markdown followed by a reserved
// suffix (e.g. the /summarize source link) as a rich message. Rich Markdown
// is GFM-compatible and tolerates unbalanced markup, so the only rewriting of
// the markdown is that of media embeds by URL, which Telegram would load
// without a click (markdown.NeutralizeRemoteMedia); it precedes cropping, so
// the limit counts the inserted characters and the crop cannot leave a new
// embed. The suffix is the bot's own and is not rewritten. The MarkdownV2
// fallback below is the safety net when Telegram rejects a message; it cannot
// embed media and gets the markdown as written. Both the rich crop and
// the legacy fallback crop reserve room for the suffix so it always reaches
// the wire. The returned message comes from the pipeline that actually
// delivered the text (nil on error).
func (b *Bot) sendRichMarkdownReplyWithSuffix(ctx context.Context, message t.Message, rawMarkdown, suffix string) (*t.Message, error) {
	logger := b.loggerFromContext(ctx)

	body := markdown.NeutralizeRemoteMedia(rawMarkdown)
	if cropped, changed := markdown.CropRichMarkdown(body, RichMessageCharLimit-len([]rune(suffix))); changed {
		logger.Warn("rich reply cropped to fit length limit",
			"original_length", len([]rune(body)), "cropped_length", len([]rune(cropped)))
		body = cropped
	}

	sent, err := b.api.SendRichMessage(ctx, buildRichMessageParams(tu.ID(message.Chat.ID), message, body+suffix))
	if err == nil {
		b.publishRichMessageSent(message.Chat.ID, sent)

		return sent, nil
	}
	if isRateLimit(err) {
		// A 429 is chat-wide and transient: the legacy fallback walks into
		// the same rate-limited window, so it is not attempted. The rate
		// limit is returned unchanged so the caller's gate logic can absorb
		// it — flattening it into a fallback error would hide the signal.
		return nil, err
	}
	if ctxDeadlineReached(ctx) {
		// A send context whose budget is spent cannot carry the fallback:
		// the rich attempt was aborted (deadline or cancellation), the
		// fallback is a guaranteed-failing call on the same dead context,
		// and its differing error would mask the abort. ctx.Err alone
		// races the transport's timeout identity here: fasthttp fires on
		// the absolute deadline a beat before the context timer marks the
		// context done, and the fallback send on the passed deadline fails
		// instantly with a mismatched error. The original error is
		// returned unchanged.
		return nil, err
	}

	logger.Warn("cannot send rich message, falling back to MarkdownV2",
		"error", err, "reply_length", len([]rune(body))+len([]rune(suffix)))

	return b.sendLegacyMarkdownV2(ctx, message, rawMarkdown, suffix)
}

// sendLegacyMarkdownV2 sends text (plus an optional reserved suffix appended
// verbatim after cropping) through the legacy MarkdownV2 sanitizer pipeline
// with the plain message character limit. The originating forum topic is
// preserved exactly as the rich path does: a fallback send must not move
// the reply out of its thread.
func (b *Bot) sendLegacyMarkdownV2(ctx context.Context, message t.Message, text, suffix string) (*t.Message, error) {
	sanitized := b.sanitizer.Sanitize(text)

	limit := TelegramCharLimit
	if suffix != "" {
		limit -= len(suffix)
	}

	cropped, changed := markdown.CropToMaxLengthMarkdownV2(sanitized, limit)
	if changed {
		cropped = b.sanitizer.Sanitize(cropped)
	}

	params := b.reply(message,
		tu.Message(tu.ID(message.Chat.ID), cropped+suffix).WithParseMode(t.ModeMarkdownV2))
	if message.MessageThreadID != 0 {
		params.MessageThreadID = message.MessageThreadID
	}

	return b.sendMessage(ctx, params)
}

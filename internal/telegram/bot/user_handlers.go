package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/content/extractor"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/support/errreport"

	"github.com/getsentry/sentry-go"
	t "github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"
	tu "github.com/mymmrac/telego/telegoutil"
)

func (b *Bot) summarizeHandler(ctx *th.Context, message t.Message) error {
	logger := b.handlerLogger(ctx)
	logger.Info("handling summarize command", "chat_id", message.Chat.ID)

	b.stats.SummarizeRequest()

	chatID := tu.ID(message.Chat.ID)
	args := strings.SplitN(message.Text, " ", 3)

	if len(args) < 2 {
		_, _ = b.sendMessage(ctx.Context(), tu.Message(
			tu.ID(message.Chat.ID),
			"Usage: /summarize <link>\r\n\r\n"+
				"Example:\r\n"+
				"/summarize https://kernel.org/get-notifications-for-your-patches.html",
		))

		return nil
	}

	url := strings.TrimSpace(args[1])
	additionalInstructions := ""
	if len(args) == 3 {
		additionalInstructions = strings.TrimSpace(args[2])
	}

	if !isValidAndAllowedURL(url) {
		logger.Warn("provided text is not a valid url")
		_, _ = b.sendMessage(ctx.Context(), b.reply(message, tu.Message(chatID, "URL is not valid.")))

		return nil
	}

	// The operation snapshot: one settings read, taken before any network
	// work so a chat with no model selected is refused without downloading
	// the page. Without an admin service the resolved model is empty by
	// construction, so that case is left to the late ErrModelNotConfigured
	// branch below.
	resolved, ok := b.resolveChatConfig(ctx.Context(), message)
	if !ok {
		logger.Warn("summarize refused: chat config resolution failed", "chat_id", message.Chat.ID)
		_, _ = b.sendMessage(ctx.Context(), b.reply(message, tu.Message(chatID, "Bot settings could not be read. Try again later.")))

		return nil
	}
	if b.admin != nil && resolved.SummarizeModel == "" {
		logger.Warn("summarize refused: no model is selected", "chat_id", message.Chat.ID)
		_, _ = b.sendMessage(ctx.Context(), b.reply(message, tu.Message(chatID, noChatModelText)))

		return nil
	}

	settings := resolved.Runtime
	article, err := b.extractor.GetArticleFromURL(ctx.Context(), url, extractor.OptionsFor(settings))
	if err != nil {
		// The extractor stack reports real defects itself; routine outcomes
		// (policy block, nothing extractable) stay log-only.
		logger.Error("cannot retrieve article using extractor", "error", err, "url_host", autoSummaryURLHost(url))
		_, _ = b.sendMessage(ctx.Context(), b.reply(message, tu.Message(chatID, "Failed to extract article content. Please check if the URL is correct.")))

		return nil
	}

	// Markdown is the preferred content: it preserves the article structure
	// (headings, lists, links, tables) for the summarization model. Plain
	// text is the fallback for pages extracted without usable structure.
	content := article.Markdown
	if content == "" {
		content = article.Text
	}

	if content == "" {
		logger.Warn("article text is empty", "url_host", autoSummaryURLHost(url))
		sentry.CaptureMessage("Article text is empty")
		_, _ = b.sendMessage(ctx.Context(), b.reply(message, tu.Message(chatID, "No text extracted from the article. This resource is not supported at the moment.")))

		return nil
	}

	var summarizeReply string
	var summarizeUsage *llm.TokenUsage

	timeout := settings.ProcessingTimeout
	err = b.runWithTimeout(ctx.Context(), chatID, timeout, func(ctx context.Context) error {
		llmCtx, cancel := b.withProcessingDeadline(ctx, timeout)
		defer cancel()

		var llmErr error
		summarizeReply, summarizeUsage, llmErr = b.llm.Summarize(llmCtx, llm.PromptScope{ChatID: message.Chat.ID}, content, additionalInstructions)

		return llmErr
	})
	if err != nil {
		if errors.Is(err, ErrRequestTimeout) {
			logger.Error("summarize request timed out", "chat_id", message.Chat.ID, "error", err)
			_, _ = b.sendMessage(ctx.Context(), b.reply(message, tu.Message(chatID, fmt.Sprintf("LLM request timed out after %s. Try again later.", adminconfig.FormatDuration(timeout)))))

			return nil
		}

		if errors.Is(err, llm.ErrModelNotConfigured) {
			logger.Warn("summarize refused: no model is selected", "chat_id", message.Chat.ID)
			_, _ = b.sendMessage(ctx.Context(), b.reply(message, tu.Message(chatID, noChatModelText)))

			return nil
		}

		b.reportError(logger, "cannot get summarize reply from llm connector", err)
		_, _ = b.sendMessage(ctx.Context(), b.reply(message, tu.Message(chatID, "LLM request error. Try again later.")))

		return nil
	}

	if summarizeUsage != nil {
		b.stats.AddUsage(summarizeUsage.PromptTokens, summarizeUsage.CompletionTokens, summarizeUsage.TotalTokens, summarizeUsage.Cost)
	}

	logger.Debug("sending summarize reply", "reply_length", len(summarizeReply))

	footerURL := b.sanitizer.EscapeURL(article.URL)
	footer := "\n\n[src](" + footerURL + ")"
	replyMarkdown := summarizeReply + footer

	// The footer is passed as a reserved suffix so cropping on either the
	// rich or the legacy fallback path cannot drop the source link.
	sent, err := b.sendRichMarkdownReplyWithSuffix(ctx.Context(), message, summarizeReply, footer)
	if err != nil {
		b.reportError(logger, "cannot send summarize reply", err, "reply_length", len(replyMarkdown))
		b.trySendReplyError(ctx.Context(), message)
	}

	// On send failure the reply is still saved to history (existing
	// behavior), without a message ID: nothing was delivered to react to.
	replyMessageID := 0
	if sent != nil {
		replyMessageID = sent.MessageID
	}
	b.saveBotReplyToHistory(ctx.Context(), message, replyMarkdown, replyMessageID)

	return nil
}

func (b *Bot) helpHandler(ctx *th.Context, message t.Message) error {
	logger := b.handlerLogger(ctx)
	logger.Info("handling help command", "chat_id", message.Chat.ID)

	chatID := tu.ID(message.Chat.ID)
	b.sendTyping(ctx.Context(), chatID)

	_, err := b.sendMessage(ctx.Context(), b.reply(message, tu.Messagef(
		chatID,
		`Instructions:
Mention the bot, reply to it to chat; text and photos are supported.

- /summarize <link> [extra notes] - Summarize a page (alias: /s)
- /reset - Clear conversation history (admins only)
- /stats - Show usage stats (admins only)
- /admin - Open the interactive admin panel (admin DMs only)
- /help - Show this help`,
	)))
	if err != nil {
		logger.Error("cannot send help message", "error", err)
		errreport.Capture(err)
		b.trySendReplyError(ctx.Context(), message)
	}

	return nil
}

func (b *Bot) startHandler(ctx *th.Context, message t.Message) error {
	logger := b.handlerLogger(ctx)
	logger.Info("handling start command", "chat_id", message.Chat.ID)

	chatID := tu.ID(message.Chat.ID)
	b.sendTyping(ctx.Context(), chatID)

	_, err := b.sendMessage(ctx.Context(), b.reply(message, tu.Message(
		chatID,
		"Hey!\r\nCheck out /help to learn how to use this bot.",
	)))
	if err != nil {
		logger.Error("cannot send start message", "error", err)
		errreport.Capture(err)
		b.trySendReplyError(ctx.Context(), message)
	}

	return nil
}

func (b *Bot) statsHandler(ctx *th.Context, message t.Message) error {
	logger := b.handlerLogger(ctx)
	logger.Info("handling stats command", "chat_id", message.Chat.ID)

	if !b.isFromAdmin(&message) {
		logger.Warn("non-admin stats request denied", "chat_id", message.Chat.ID)
		_, _ = b.sendMessage(ctx.Context(), b.reply(message, tu.Message(tu.ID(message.Chat.ID), "This command is available only to administrators.")))

		return nil
	}

	chatID := tu.ID(message.Chat.ID)
	b.sendTyping(ctx.Context(), chatID)

	statsJSON := "```json\n" + b.statsDocument(ctx.Context()) + "\n```"
	_, err := b.sendRichMarkdownReply(ctx.Context(), message, "Current bot stats:\n"+statsJSON)
	if err != nil {
		logger.Error("cannot send stats message", "error", err)
		errreport.Capture(err)
		b.trySendReplyError(ctx.Context(), message)
	}

	return nil
}

// statsDocument renders the /stats JSON: the general counters, then the live
// history and alerts block when a provider is wired. The live block is
// computed per request and never persisted.
func (b *Bot) statsDocument(ctx context.Context) string {
	if b.liveStatus == nil {
		return statistics.GeneralJSON(b.stats.GeneralSnapshot())
	}

	return statistics.StatusJSON(b.stats.GeneralSnapshot(), b.liveStatus(ctx))
}

func (b *Bot) resetHandler(ctx *th.Context, message t.Message) error {
	logger := b.handlerLogger(ctx)
	logger.Info("handling reset command", "chat_id", message.Chat.ID)

	if !b.isFromAdmin(&message) {
		logger.Warn("non-admin reset request denied", "chat_id", message.Chat.ID)
		_, _ = b.sendMessage(ctx.Context(), b.reply(message, tu.Message(tu.ID(message.Chat.ID), "This command is available only to administrators.")))

		return nil
	}

	chatID := message.Chat.ID
	b.sendTyping(ctx.Context(), tu.ID(chatID))

	if err := b.ResetChatHistory(ctx.Context(), chatID); err != nil {
		logger.Error("cannot reset chat history", "chat_id", chatID, "error", err)
		errreport.Capture(err)

		// The history is still there: say so instead of confirming a reset
		// that did not happen. The reset statistic stays untouched.
		if _, sendErr := b.sendMessage(ctx.Context(), b.reply(message, tu.Message(tu.ID(chatID), "Could not reset the chat history. Try again later."))); sendErr != nil {
			logger.Debug("cannot send reset failure notice", "chat_id", chatID, "error", sendErr)
		}

		return nil
	}
	b.stats.ChatHistoryReset()

	_, err := b.sendMessage(ctx.Context(), b.reply(message, tu.Message(tu.ID(chatID), "Okay, let's start fresh.")))
	if err != nil {
		logger.Error("cannot send reset confirmation", "error", err)
		errreport.Capture(err)
		b.trySendReplyError(ctx.Context(), message)
	}

	return nil
}

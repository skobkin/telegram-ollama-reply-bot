package bot

import (
	"context"
	"errors"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/support/errreport"
	"telegram-ollama-reply-bot/internal/telegram/msgdesc"
	"telegram-ollama-reply-bot/internal/tooluse"

	t "github.com/mymmrac/telego"
)

func scopeFromMessage(message t.Message) state.ConversationScope {
	return state.ConversationScope{
		ChatID:  message.Chat.ID,
		TopicID: message.MessageThreadID,
	}
}

// confirmedSendContext derives the bounded, cancellation-free context for the
// history work of one confirmed send (the bot message append, the quote lookup
// and the reaction replay). The turn context may be canceled by then, so a
// delivered message must not vanish from history. It must be created before
// the first store call of that work.
func confirmedSendContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), tooluse.ConfirmedSendRecordTimeout)
}

func (b *Bot) saveChatMessageToHistory(ctx context.Context, msg state.Message) (state.AppendResult, error) {
	return b.history.AppendMessage(ctx, state.ConversationScope{
		ChatID:  msg.ChatID,
		TopicID: msg.TopicID,
	}, msg)
}

func (b *Bot) saveBotReplyToHistory(ctx context.Context, replyTo t.Message, text string, messageID int) {
	ctx, cancel := confirmedSendContext(ctx)
	defer cancel()

	scope := scopeFromMessage(replyTo)
	b.loggerFromContext(ctx).Debug("saving bot reply to history", "chat_id", scope.ChatID, "topic_id", scope.TopicID, "reply_length", len(text))

	msg := state.Message{
		Text:      text,
		MessageID: messageID,
	}

	if replyTo.ReplyToMessage != nil {
		if replyData := b.quotedMessageData(ctx, *replyTo.ReplyToMessage); replyData != nil {
			msg.ReplyTo = replyData
		}
	}

	b.recordBotMessage(ctx, scope, msg)
}

// RecordBotMessage appends one message authored by the bot to the retained
// history of scope and is the single path for doing so: text replies and
// confirmed non-text sends (polls, stickers, charts, delivered reminders) both
// come through here. It stamps bot authorship and the scope, defaults the
// timestamp, and — for a message with a real Telegram ID — applies the
// reactions that arrived during the send window. Callers pass only content
// that Telegram confirmed; it implements tooluse.OutgoingRecorder. The history
// work runs on a bounded context detached from ctx's cancellation, and a store
// failure is logged, not returned: the send already happened.
func (b *Bot) RecordBotMessage(ctx context.Context, scope state.ConversationScope, msg state.Message) {
	ctx, cancel := confirmedSendContext(ctx)
	defer cancel()

	b.recordBotMessage(ctx, scope, msg)
}

// recordBotMessage is RecordBotMessage on a context the caller already bounded
// for a confirmed send.
func (b *Bot) recordBotMessage(ctx context.Context, scope state.ConversationScope, msg state.Message) {
	me := b.identity()
	botName := strings.TrimSpace(me.FirstName)
	if botName == "" {
		botName = me.Username
	}

	msg.Name = botName
	msg.Username = me.Username
	msg.IsMe = true
	msg.ChatID = scope.ChatID
	msg.TopicID = scope.TopicID
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = time.Now().UTC()
	}

	result, err := b.history.AppendMessage(ctx, scope, msg)
	if err != nil {
		// Without the stored message there is nothing for held reactions to
		// target, so the replay is skipped too.
		b.loggerFromContext(ctx).Error("cannot record bot message in history",
			"chat_id", scope.ChatID, "topic_id", scope.TopicID, "message_id", msg.MessageID, "error", err)
		errreport.Capture(err)

		return
	}
	if result.Status == state.AppendAlreadyPresent {
		// The message is retained either way, so held reactions still have a
		// target; the first stored copy is kept unchanged.
		b.loggerFromContext(ctx).Debug("bot message already in history",
			"chat_id", scope.ChatID, "topic_id", scope.TopicID, "message_id", msg.MessageID)
	}

	if msg.MessageID > 0 {
		// Telegram delivers reactions as soon as the sent message becomes
		// visible, potentially before this insertion: apply anything held
		// during the send window, in update order.
		b.replayPendingReactions(ctx, scope.ChatID, msg.MessageID)
	}
}

// Telegram's stand-in users for messages that no single user can be credited
// with.
const (
	channelBotUserID        = 136817688
	groupAnonymousBotUserID = 1087968824
)

func isSharedSender(message t.Message) bool {
	if message.SenderChat != nil {
		return true
	}

	return message.From != nil && (message.From.ID == channelBotUserID || message.From.ID == groupAnonymousBotUserID)
}

func (b *Bot) tgUserMessageToMessageData(ctx context.Context, message t.Message, isUserRequest bool) state.Message {
	msg := state.Message{
		IsUserRequest: isUserRequest,
		ChatID:        message.Chat.ID,
		TopicID:       message.MessageThreadID,
		MessageID:     message.MessageID,
		CreatedAt:     time.Now().UTC(),
		Text:          extractMessageText(message),
	}

	if message.Date != 0 {
		msg.CreatedAt = time.Unix(message.Date, 0).UTC()
	}
	// Non-photo, non-text content (stickers, polls, voice notes, ...) is kept
	// as a short text description so it is not an empty, unreferenceable
	// entry. Photos keep their dedicated image path below.
	msg.Attachment = msgdesc.Describe(&message)
	if message.From != nil {
		msg.Name = message.From.FirstName
		msg.Username = message.From.Username
		msg.FromID = message.From.ID
	}
	msg.SharedSender = isSharedSender(message)

	if len(message.Photo) > 0 {
		b.loggerFromContext(ctx).Debug("message contains photo", "message_id", message.MessageID, "photo_sizes", len(message.Photo))

		photo := message.Photo[len(message.Photo)-1]
		msg.HasImage = true
		msg.ImageMeta = &state.ImageMeta{
			FileID:       photo.FileID,
			FileUniqueID: photo.FileUniqueID,
			Width:        photo.Width,
			Height:       photo.Height,
			FileSize:     photo.FileSize,
		}
	}

	if message.ReplyToMessage != nil {
		msg.ReplyTo = b.quotedMessageData(ctx, *message.ReplyToMessage)
	}

	return msg
}

// quotedMessageData converts one quoted message for history storage, or
// returns nil when the quote must not carry content into conversational
// context. Preview presentation text is excluded outright at any depth.
// Quotes of the bot's own messages resolve to their stored conversation
// copy instead of the rendered wire text: the wire form can carry
// presentation-only metadata (the tool-history block on final replies,
// preview text on live previews), while the stored entry holds the clean
// answer with correct bot attribution. When the stored copy is unavailable
// (restart, reset, history eviction), the rendered wire text is used with
// the tool-history presentation stripped, so the quote keeps its subject
// without re-importing presentation metadata.
func (b *Bot) quotedMessageData(ctx context.Context, quoted t.Message) *state.Message {
	if b.previews.isPreviewMessage(quoted.Chat.ID, quoted.MessageID) {
		return nil
	}
	if quoted.From != nil && quoted.From.ID == b.me.ID {
		if stored := b.storedBotReply(ctx, scopeFromMessage(quoted), quoted.MessageID); stored != nil {
			return stored
		}

		data := b.tgUserMessageToMessageData(ctx, quoted, false)
		cleaned := stripToolHistoryPresentation(data.Text)
		// The only caption-less photos the bot sends are generated charts.
		// Describe one like the stored entry would be, and drop its image
		// metadata so the vision model is never asked to describe the bot's
		// own output.
		if data.Attachment == nil && data.HasImage && strings.TrimSpace(cleaned) == "" {
			data.Attachment = msgdesc.Chart("", "")
			data.HasImage = false
			data.ImageMeta = nil
		}
		// A quoted bot poll, sticker or chart has no text but is a real
		// answer to refer to: its attachment keeps the quote alive.
		if (strings.TrimSpace(cleaned) == "" && data.Attachment == nil) || isPreviewPresentation(cleaned) {
			// Preview-shaped text — a snapshot of a preview whose registry
			// identity was long evicted — is presentation, not an answer.
			return nil
		}
		data.Text = cleaned
		data.IsMe = true

		return &data
	}

	data := b.tgUserMessageToMessageData(ctx, quoted, false)

	return &data
}

// storedBotReply looks up the bot's stored copy of one of its own messages
// by Telegram message ID within the scope. The copy is shallow and carries
// no reply ancestry: the quoted answer enters context once, and its stored
// ReplyTo chain would re-embed the whole reply lineage, growing linearly
// with consecutive reply-to-bot turns and reintroducing context that
// summarization already folded away. It returns nil when history does not
// hold that message, and also when history cannot be read: the caller then
// falls back to the wire text, which is the same path as a message that is no
// longer stored.
func (b *Bot) storedBotReply(ctx context.Context, scope state.ConversationScope, messageID int) *state.Message {
	snapshot, err := b.history.Snapshot(ctx, scope)
	if err != nil {
		b.loggerFromContext(ctx).Warn("cannot look up stored bot reply",
			"chat_id", scope.ChatID, "topic_id", scope.TopicID, "message_id", messageID, "error", err)

		return nil
	}
	for i := len(snapshot.Messages) - 1; i >= 0; i-- {
		m := snapshot.Messages[i]
		if m.IsMe && m.MessageID == messageID {
			stored := m
			stored.ReplyTo = nil

			return &stored
		}
	}

	return nil
}

// ResetChatHistory drops all retained history of one chat. A store error is
// returned: the caller must not report a reset that did not happen.
func (b *Bot) ResetChatHistory(ctx context.Context, chatID int64) error {
	b.loggerFromContext(ctx).Info("resetting chat history", "chat_id", chatID)

	return b.history.ResetChat(ctx, chatID)
}

// maxSummarizeChunksPerPass bounds the work one summarize trigger performs.
// Normal operation needs a single chunk; a cleared-summary rebuild continues
// across later triggers instead of bursting a long LLM chain at once.
const maxSummarizeChunksPerPass = 8

// maybeSummarizeHistory folds history past the window into the summary,
// using the window, threshold, deadline and image setting of the turn's
// settings snapshot.
func (b *Bot) maybeSummarizeHistory(ctx context.Context, message t.Message, silent bool, runtime adminconfig.RuntimeSettings, images llmcontext.ImageRecognition) {
	scope := scopeFromMessage(message)
	snapshot, err := b.history.Snapshot(ctx, scope)
	if err != nil {
		b.logSummarizerStoreError(ctx, scope, "cannot read history for summarization", err)

		return
	}
	if len(snapshot.Messages) == 0 {
		return
	}

	limit := runtime.HistoryWindow
	threshold := runtime.HistorySummaryThreshold
	if limit <= 0 {
		return
	}

	historyLen := len(snapshot.Messages)
	unsummarized := historyLen - snapshot.SummaryMessageCount
	if unsummarized <= limit+threshold {
		return
	}

	end := historyLen - limit
	start := snapshot.SummaryMessageCount
	if start >= end {
		return
	}

	workCtx, cancel := b.withProcessingDeadline(ctx, runtime.ProcessingTimeout)
	defer cancel()

	// An ordinary crossing accumulated about threshold+1 messages since the
	// last summarization: one request covers it, as it always has. Only a
	// cleared-summary rebuild (a reaction change or head trim on already-
	// summarized history, or a backlog left by a failing summarizer) faces
	// more than that at once — far beyond one summarize request, and
	// potentially beyond the summarizer's context window. Such a rebuild is
	// done in threshold-sized chunks over the fixed range observed at
	// trigger time, committing each so concurrent invalidation only costs
	// the current chunk; whatever remains continues on later triggers.
	if end-start <= 2*max(threshold, 1) {
		b.summarizeHistorySlice(workCtx, scope, start, end, silent, images)

		return
	}

	chunkSize := max(threshold, 1)
	for chunks := 0; start < end && chunks < maxSummarizeChunksPerPass; chunks++ {
		chunkEnd := min(start+chunkSize, end)
		if !b.summarizeHistorySlice(workCtx, scope, start, chunkEnd, silent, images) {
			return
		}
		start = chunkEnd
	}
}

// logSummarizerStoreError logs a store failure that ends a summarization pass.
// A stale commit (history changed under the summary) and a done context are
// routine and stay at debug level; any other error is a real storage failure
// and is a warning. The pass always stops: the next turn retries from a fresh
// read. The reply turn that follows reports the unreadable history itself, so
// the summarizer does not capture the error a second time.
func (b *Bot) logSummarizerStoreError(ctx context.Context, scope state.ConversationScope, msg string, err error) {
	logger := b.loggerFromContext(ctx)
	if errors.Is(err, state.ErrStale) || errreport.IsContextError(err) {
		logger.Debug(msg+": history changed or context done",
			"chat_id", scope.ChatID, "topic_id", scope.TopicID, "error", err)

		return
	}

	logger.Warn(msg, "chat_id", scope.ChatID, "topic_id", scope.TopicID, "error", err)
}

// summarizeHistorySlice summarizes raw history range [start, end), folding
// the cached summary into the request, and commits it against the history
// revision it was built from. It reports whether the slice was processed;
// false means the range no longer aligns with the stream (concurrent trim,
// reset, or summarizer), the LLM call failed, or the commit was invalidated
// by a concurrent history change.
func (b *Bot) summarizeHistorySlice(ctx context.Context, scope state.ConversationScope, start, end int, silent bool, images llmcontext.ImageRecognition) bool {
	snapshot, err := b.history.Snapshot(ctx, scope)
	if err != nil {
		b.logSummarizerStoreError(ctx, scope, "cannot read history for summarization", err)

		return false
	}
	if start >= end || end > len(snapshot.Messages) || snapshot.SummaryMessageCount != start {
		return false
	}

	slice := b.hydrateMessagesWithImageDescriptions(ctx, snapshot.Messages[start:end], images)

	text := llmcontext.RenderMessagesPlainText(slice)
	if snapshot.EarlierSummary != "" {
		text = "Earlier conversation summary:\n" + snapshot.EarlierSummary + "\n\nRecent messages:\n" + text
	}

	var summary string
	var usage *llm.TokenUsage
	if silent {
		summary, usage, err = b.llm.SummarizeSilent(ctx, llm.PromptScope{ChatID: scope.ChatID}, text, "")
	} else {
		summary, usage, err = b.llm.Summarize(ctx, llm.PromptScope{ChatID: scope.ChatID}, text, "")
	}
	if errors.Is(err, llm.ErrModelNotConfigured) {
		// No model selected: the history stays unsummarized until an admin
		// picks one; an operator state, not a defect.
		b.loggerFromContext(ctx).Debug("history not summarized: no model is selected", "chat_id", scope.ChatID, "topic_id", scope.TopicID)

		return false
	}
	if err != nil {
		b.reportError(b.loggerFromContext(ctx), "failed to summarize history", err, "chat_id", scope.ChatID, "topic_id", scope.TopicID)

		return false
	}
	if usage != nil {
		b.stats.AddUsage(usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens, usage.Cost)
	}
	if err := b.history.SetEarlierSummary(ctx, scope, summary, end, snapshot.Revision); err != nil {
		// A stale commit means history changed while the summary was being
		// generated (reaction change, trim, reset): the summary is discarded
		// rather than restoring stale context.
		b.logSummarizerStoreError(ctx, scope, "cannot commit history summary", err)

		return false
	}

	return true
}

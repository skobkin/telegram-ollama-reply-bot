package bot

import (
	"context"
	"errors"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/state"

	t "github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"
)

// requestContextMessageDataKey is the context key for storing processed message data in request context
const requestContextMessageDataKey = "message_data"

// ingressOutcome is what the ingress append did with an incoming message.
type ingressOutcome int

const (
	// ingressNotRecorded: the append failed, or the outbox queued the
	// message (it cannot be read yet). The zero value, so a missing outcome
	// fails closed.
	ingressNotRecorded ingressOutcome = iota
	// ingressRecorded: the message was stored.
	ingressRecorded
	// ingressRepeated: the message was already stored; a redelivery.
	ingressRepeated
)

// ingressOutcomeKey carries chatHistory's ingressOutcome on the handler
// context.
type ingressOutcomeKey struct{}

// dmAdminsOnlyGate enforces BOT__DM_ADMINS_ONLY: when enabled, private-chat
// messages from non-admin users are dropped before any catalog, whitelist,
// history, stats, command, or LLM side effect. Admins are identified solely by
// the BOT__ADMIN_IDS trust root, so an empty admin list drops every private
// message. The drop is silent: a reply would itself be a side effect and an
// abuse vector for arbitrary DM users. Group chats are never affected.
func (b *Bot) dmAdminsOnlyGate(ctx *th.Context, update t.Update) error {
	message := update.Message
	if message == nil || !b.cfg.DMAdminsOnly || message.Chat.Type != t.ChatTypePrivate || b.isFromAdmin(message) {
		return ctx.Next(update)
	}

	logger := b.handlerLogger(ctx).With("chat_id", message.Chat.ID)
	if message.From != nil {
		logger = logger.With("from_id", message.From.ID)
	}
	logger.Info("dropping non-admin private message (BOT__DM_ADMINS_ONLY)")

	return nil
}

func (b *Bot) requestLogger(ctx *th.Context, update t.Update) error {
	requestID, err := logging.NewRequestID()
	if err != nil {
		return err
	}

	baseLogger := b.loggerFromContext(ctx.Context())
	requestLogger := baseLogger.With("update_id", update.UpdateID)

	if update.Message != nil {
		requestLogger = requestLogger.With(
			"chat_id", update.Message.Chat.ID,
			"message_id", update.Message.MessageID,
			"chat_type", update.Message.Chat.Type,
		)
		if update.Message.From != nil {
			requestLogger = requestLogger.With("from_id", update.Message.From.ID)
		}
	}

	requestCtx := logging.WithRequestLogger(ctx.Context(), requestLogger, requestID)
	ctx = ctx.WithContext(requestCtx)
	b.handlerLogger(ctx).Debug("request context initialized")

	return ctx.Next(update)
}

func (b *Bot) chatTypeStatsCounter(ctx *th.Context, update t.Update) error {
	message := update.Message
	logger := b.handlerLogger(ctx)

	if message == nil {
		logger.Debug("stats middleware skipped update without message")

		return ctx.Next(update)
	}

	switch message.Chat.Type {
	case t.ChatTypeGroup, t.ChatTypeSupergroup:
		if b.isMentionOfMe(*message) || b.isReplyToMe(*message) {
			logger.Debug("counting group request in stats", "chat_type", message.Chat.Type)
			b.stats.GroupRequest()
		}
	case t.ChatTypePrivate:
		logger.Debug("counting private request in stats", "chat_type", message.Chat.Type)
		b.stats.PrivateRequest()
	}

	return ctx.Next(update)
}

// The database operations of the ingress middleware, as reported to the
// database health hook.
const (
	databaseOpChatCatalog = "chat_catalog"
	databaseOpAccessCheck = "access_check"
)

// SetDatabaseHealth sets who hears how the database operations of the
// incoming messages ended: op names the operation, err is nil for a success.
// Cancelled updates are not reported. Call it before Run; nil, the default,
// reports nothing.
func (b *Bot) SetDatabaseHealth(report func(op string, err error)) {
	b.databaseHealth = report
}

func (b *Bot) reportDatabase(ctx context.Context, op string, err error) {
	if b.databaseHealth != nil && !errors.Is(ctx.Err(), context.Canceled) {
		b.databaseHealth(op, err)
	}
}

func (b *Bot) collectChatCatalog(ctx *th.Context, update t.Update) error {
	message := update.Message
	if message == nil || b.admin == nil {
		return ctx.Next(update)
	}

	entry := adminconfig.ChatCatalogEntry{
		ChatID:      message.Chat.ID,
		ChatType:    message.Chat.Type,
		Title:       message.Chat.Title,
		Username:    message.Chat.Username,
		DisplayName: chatDisplayName(message.Chat),
		FirstSeenAt: time.Now().UTC(),
		LastSeenAt:  time.Now().UTC(),
	}
	err := b.admin.Store().UpsertChatCatalog(ctx.Context(), entry)
	b.reportDatabase(ctx.Context(), databaseOpChatCatalog, err)
	if err != nil {
		b.handlerLogger(ctx).Warn("failed to update chat catalog", "chat_id", message.Chat.ID, "error", err)
	}

	return ctx.Next(update)
}

// unknownCommandHandler drops commands outside the supported user-facing
// set (including removed legacy admin commands) before the conversation
// pipeline: they never reach history, statistics, or the LLM. The drop is
// silent by operator decision — a reply would be an abuse vector.
func (b *Bot) unknownCommandHandler(ctx *th.Context, message t.Message) error {
	command := "unknown"
	if matches := th.CommandRegexp.FindStringSubmatch(message.Text); len(matches) == th.CommandMatchGroupsLen {
		command = "/" + matches[th.CommandMatchCmdGroup]
	}

	b.handlerLogger(ctx).Debug("dropping unknown command", "command", command)

	return nil
}

func (b *Bot) accessGate(ctx *th.Context, update t.Update) error {
	message := update.Message
	if message == nil || b.admin == nil {
		return ctx.Next(update)
	}

	if b.isBootstrapAdminCommand(message) {
		return ctx.Next(update)
	}

	adminDM := b.isAdminDM(message)
	allowed, err := b.admin.ShouldAllowChat(ctx.Context(), message.Chat.ID, adminDM)
	// An admin's private chat is allowed without reading the database.
	if !adminDM {
		b.reportDatabase(ctx.Context(), databaseOpAccessCheck, err)
	}
	if err != nil {
		return err
	}
	if allowed {
		return ctx.Next(update)
	}

	b.handlerLogger(ctx).Info("ignoring non-whitelisted chat", "chat_id", message.Chat.ID)

	return nil
}

// isBootstrapAdminCommand is the narrow empty-admin-list bootstrap exception:
// with BOT__ADMIN_IDS empty and BOT__DM_ADMINS_ONLY off, a private /admin
// command is admitted so the admin UI can answer with the setup diagnostic
// (how to set BOT__ADMIN_IDS, including the sender's ID). Nothing else
// qualifies, no administrative functionality exists without admins, and the
// earlier dmAdminsOnlyGate still drops every private message when the
// restriction is enabled — the exception cannot bypass it.
func (b *Bot) isBootstrapAdminCommand(message *t.Message) bool {
	if len(b.cfg.AdminIDs) > 0 || b.cfg.DMAdminsOnly || message.Chat.Type != t.ChatTypePrivate {
		return false
	}

	matches := th.CommandRegexp.FindStringSubmatch(message.Text)
	if len(matches) != th.CommandMatchGroupsLen {
		return false
	}

	return strings.EqualFold(matches[th.CommandMatchCmdGroup], "admin")
}

func (b *Bot) chatHistory(ctx *th.Context, update t.Update) error {
	message := update.Message
	logger := b.handlerLogger(ctx)

	if message == nil {
		logger.Debug("history middleware skipped update without message")

		return ctx.Next(update)
	}

	logger.Debug("saving message to history", "chat_id", message.Chat.ID, "has_image", len(message.Photo) > 0)

	// Process message and store in context
	msgData := b.tgUserMessageToMessageData(b.handlerContext(ctx), *message, false)
	ctx = ctx.WithValue(requestContextMessageDataKey, msgData)

	// The turn's epoch pin starts at the ingress append, so the turn fails
	// closed when the history backend restarts after the message was
	// recorded (docs/specs/history_service_integration.md §3). It is placed
	// after the conversion: the quoted-message read there must not bind it.
	pinned, _ := state.WithEpochPin(b.handlerContext(ctx))
	ctx = ctx.WithContext(pinned)

	// Save to history. The outcome goes on the handler context, where
	// answerableMessage decides whether the message is answered.
	result, err := b.saveChatMessageToHistory(b.handlerContext(ctx), msgData)
	// A catch-up update is done once the append returned, whatever the
	// outcome: the gate may release the next one.
	markUpdateRecorded(ctx)
	outcome := ingressNotRecorded
	switch {
	case err != nil:
		b.reportError(logger, "cannot save message to history", err,
			"chat_id", message.Chat.ID, "message_id", message.MessageID)
	case result.Status == state.AppendQueued:
		logger.Info("message queued for history, not answering",
			"chat_id", message.Chat.ID, "message_id", message.MessageID)
	case result.Status == state.AppendAlreadyPresent:
		logger.Debug("message already in history",
			"chat_id", message.Chat.ID, "message_id", message.MessageID)
		outcome = ingressRepeated
	case result.Status == state.AppendStored:
		outcome = ingressRecorded
	}
	ctx = ctx.WithValue(ingressOutcomeKey{}, outcome)

	return ctx.Next(update)
}

// answerableMessage is registered right after chatHistory. It ends the chain
// for a message that was repeated (handled on its first delivery), not
// recorded (a reply would be built from a history without it), or old
// (dropStaleCommand's verdict): such a message gets no reply, proactive
// decision, link auto-summary or request statistics. Other updates pass.
func (b *Bot) answerableMessage(ctx *th.Context, update t.Update) error {
	if update.Message == nil {
		return ctx.Next(update)
	}

	outcome, _ := ctx.Value(ingressOutcomeKey{}).(ingressOutcome)
	var reason string
	switch {
	case outcome == ingressRepeated:
		reason = "repeated"
	case outcome != ingressRecorded:
		reason = "not_recorded"
	default:
		age, old := oldMessageAge(ctx)
		if !old {
			return ctx.Next(update)
		}
		b.oldMessagesSkipped.Add(1)
		// INFO, unlike the other reasons: a clock ahead of Telegram's or a
		// backlog after an outage silences the bot, and this line says why.
		b.handlerLogger(ctx).Info("not answering old message", "reason", "old",
			"age", age.Round(time.Second),
			"chat_id", update.Message.Chat.ID, "message_id", update.Message.MessageID)

		return nil
	}

	b.handlerLogger(ctx).Debug("not answering message", "reason", reason)

	return nil
}

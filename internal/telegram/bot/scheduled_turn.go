package bot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"
)

// scheduledReplyPrefix starts the message a scheduled task posts, as "🔔 "
// starts a reminder.
const scheduledReplyPrefix = "🕛 "

// errScheduledRunFailed is the content-free failure of a scheduled task run.
// The scheduler logs the error it is given, and the task's prompt must never
// reach a log, so a failed run carries only a fixed class.
var errScheduledRunFailed = errors.New("scheduled task run failed")

// scheduledTaskRunner is the contract the bot fulfils for the scheduler.
var _ reminders.TaskRunner = (*Bot)(nil)

// RunScheduledTask runs a scheduled task's stored prompt as a conversation
// turn in the task's chat and topic (reminders.TaskRunner). No message
// triggered the turn: it replies to nothing and has no requester, so its tools
// never run with anyone's authority, a task an admin created included. The
// chat configuration is resolved when the run fires; the turn is bounded by
// the scheduled_task_timeout setting (processing_timeout when 0), may use
// every tool except the ones that change the schedule, and fails silently:
// the scheduler tells the chat about a failed run, with no error text.
//
// What is posted is prefixed and recorded in the retained history as a bot
// message. The prompt is neither a user message nor recorded, and is never
// logged. The outcome is delivered when the turn posted text or applied a
// side effect (a poll, a sticker), silent when the model chose to say
// nothing, and failed otherwise.
func (b *Bot) RunScheduledTask(ctx context.Context, task reminders.Reminder, occurrence time.Time, trigger reminders.RunTrigger) (reminders.Outcome, error) {
	// The run counts with the update handlers in the shutdown report.
	b.runningHandlers.Add(1)
	defer b.runningHandlers.Add(-1)

	chatID := task.Scope.ChatID
	logger := b.logger.With("task_id", task.ID)
	if requestID, err := logging.NewRequestID(); err == nil {
		ctx = logging.WithRequestLogger(ctx, logger, requestID)
	} else {
		ctx = logging.WithLogger(ctx, logger)
	}

	resolved, err := b.resolveChatConfigByID(ctx, chatID)
	if err != nil {
		logger.Warn("failed to resolve chat config for a scheduled task", "chat_id", chatID, "topic_id", task.Scope.TopicID, "error", err)

		return reminders.OutcomeFailed, fmt.Errorf("%w: chat config unavailable", errScheduledRunFailed)
	}
	if timeout := resolved.Runtime.ScheduledTaskTimeout; timeout > 0 {
		resolved.Runtime.ProcessingTimeout = timeout
	}

	chat, creator := b.scheduledTaskNames(ctx, task)
	target := turnTarget{
		ChatID:    chatID,
		ChatType:  chat.ChatType,
		ChatTitle: chat.Title,
		TopicID:   task.Scope.TopicID,
	}
	if target.ChatType == "" {
		target.ChatType = fallbackChatType(task.Scope)
	}

	effects := b.runTurn(ctx, target, state.Message{}, resolved, turnOptions{
		trigger:      llmcontext.TriggerScheduled,
		errorPolicy:  silentErrors,
		delivery:     deliverAndRecord,
		withPreview:  true,
		allowedTools: b.scheduledAllowedTools(),
		scheduled: &llmcontext.ScheduledTask{
			Prompt:      task.Prompt,
			CreatorName: creator,
			CreatedAt:   task.CreatedAt,
			Occurrence:  occurrence,
			Manual:      trigger == reminders.RunTriggerManual,
			PreviousRun: task.LastRunAt,
		},
		replyPrefix: scheduledReplyPrefix,
	})

	return scheduledOutcome(effects)
}

// scheduledOutcome maps the turn's effects to the scheduler's outcome.
func scheduledOutcome(effects turnEffects) (reminders.Outcome, error) {
	if effects.Failure != turnFailureNone {
		return reminders.OutcomeFailed, fmt.Errorf("%w: %s", errScheduledRunFailed, turnFailureClass(effects.Failure))
	}
	if effects.TextConfirmed || effects.OtherSideEffectsConfirmed {
		return reminders.OutcomeDelivered, nil
	}

	return reminders.OutcomeSilent, nil
}

// turnFailureClass names a failure for the content-free run error.
func turnFailureClass(failure turnFailure) string {
	switch failure {
	case turnFailureTimeout:
		return "timeout"
	case turnFailureCancelled:
		return "cancelled"
	case turnFailureDelivery:
		return "delivery"
	case turnFailureHistory:
		return "history unavailable"
	case turnFailureGeneration, turnFailureNone:
	}

	return "generation"
}

// scheduledAllowedTools is the tool allowlist of a scheduled run: every
// registered tool except the ones that create, change or remove scheduled
// items, so a task cannot schedule more work. It is never nil: a nil
// allowlist means the full registry.
func (b *Bot) scheduledAllowedTools() []string {
	denied := b.tools.ScheduleChangingToolNames()
	names := b.tools.ToolNames()
	allowed := make([]string, 0, len(names))
	for _, name := range names {
		if !slices.Contains(denied, name) {
			allowed = append(allowed, name)
		}
	}

	return allowed
}

// resolveChatConfigByID resolves the chat configuration when a task fires,
// like resolveChatConfig does for an incoming message.
func (b *Bot) resolveChatConfigByID(ctx context.Context, chatID int64) (adminconfig.ResolvedChatConfig, error) {
	if b.admin == nil {
		return adminconfig.ResolvedChatConfig{Runtime: adminconfig.DefaultRuntimeSettings()}, nil
	}

	return b.admin.ResolveChatConfig(ctx, chatID)
}

// scheduledTaskNames reads the task's chat and the display name of its creator
// from the chat catalog (a person is the catalog entry of their private chat).
// A catalog that cannot be read, or has no entry, leaves them empty: the run
// goes on, and the prompt names the creator "a chat member". A numeric ID is
// never a name.
func (b *Bot) scheduledTaskNames(ctx context.Context, task reminders.Reminder) (chat adminconfig.ChatCatalogEntry, creator string) {
	if b.admin == nil {
		return chat, ""
	}

	entries, err := b.admin.ChatList(ctx)
	if err != nil {
		b.loggerFromContext(ctx).Warn("cannot read the chat catalog for a scheduled task", "error", err)

		return chat, ""
	}

	for _, entry := range entries {
		switch {
		case entry.ChatID == task.Scope.ChatID:
			chat = entry
		case task.CreatorUserID > 0 && entry.ChatID == task.CreatorUserID:
			creator = catalogPersonName(entry)
		}
	}
	if task.CreatorUserID > 0 && task.CreatorUserID == task.Scope.ChatID {
		creator = catalogPersonName(chat)
	}

	return chat, creator
}

// catalogPersonName is the name of a person from their catalog entry.
func catalogPersonName(entry adminconfig.ChatCatalogEntry) string {
	switch {
	case entry.DisplayName != "":
		return entry.DisplayName
	case entry.Username != "":
		return "@" + entry.Username
	default:
		return strings.TrimSpace(entry.Title)
	}
}

// fallbackChatType guesses the chat type of a chat the catalog does not know:
// positive IDs are private chats, a topic exists only in a supergroup.
func fallbackChatType(scope state.ConversationScope) string {
	switch {
	case scope.ChatID > 0:
		return "private"
	case scope.TopicID != 0:
		return "supergroup"
	default:
		return "group"
	}
}

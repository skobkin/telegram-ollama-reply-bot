package bot

import (
	"context"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/state"

	t "github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"
)

// Old messages (docs/specs/history_service_integration.md §7): a message older
// than the admin-set age is recorded but gets no reply, proactive
// participation, link auto-summary or bot reaction. Old commands and replies to
// admin prompts are ignored. Callback queries are not age-checked.

const (
	// futureDateToleranceWhenOff is how far in the future a message date may
	// be before it is logged as clock skew while the old-message rule is off;
	// with the rule on the age itself is the tolerance.
	futureDateToleranceWhenOff = 10 * time.Minute
	// futureDateWarnInterval bounds the clock-skew warning to one per window.
	futureDateWarnInterval = 10 * time.Minute

	// historyCommitReplayTimeout bounds the reaction replay OnHistoryCommitted
	// runs on the outbox flush worker, which must not stall.
	historyCommitReplayTimeout = 5 * time.Second
)

// messageOldKey carries dropStaleCommand's verdict on the handler context: the
// message's age, present only when the message is old.
type messageOldKey struct{}

// oldMessageAge reads the verdict dropStaleCommand put on the context: the age
// and true for an old message; false when the message is not old or the check
// never ran for the update.
func oldMessageAge(ctx *th.Context) (time.Duration, bool) {
	age, old := ctx.Value(messageOldKey{}).(time.Duration)

	return age, old
}

// staleMessageAge resolves the old-message age. Without the admin service, or
// when the settings cannot be read, the default applies.
func (b *Bot) staleMessageAge(ctx *th.Context) (time.Duration, bool) {
	if b.admin != nil {
		age, enabled, err := b.admin.StaleMessageAge(ctx.Context())
		if err == nil {
			return age, enabled
		}
		b.handlerLogger(ctx).Debug("cannot read the stale message age, using the default", "error", err)
	}

	return adminconfig.DefaultStaleMessageAge.Duration()
}

// dropStaleCommand is the early half of the old-message rule, registered right
// after the access gate. It resolves the age once per update and puts the
// verdict on the handler context for answerableMessage. An old message that
// would end before the history (endsBeforeHistory) is dropped here, unrecorded;
// every other message, old or not, goes on to be recorded.
func (b *Bot) dropStaleCommand(ctx *th.Context, update t.Update) error {
	message := update.Message
	if message == nil || message.Date == 0 {
		return ctx.Next(update)
	}

	limit, enabled := b.staleMessageAge(ctx)
	age := time.Since(time.Unix(message.Date, 0))
	b.warnFutureDate(ctx, age, limit, enabled)

	if !enabled || age <= limit {
		return ctx.Next(update)
	}

	if b.endsBeforeHistory(ctx, update) {
		b.handlerLogger(ctx).Info("dropping old message", "age", age.Round(time.Second))

		return nil
	}

	return ctx.WithValue(messageOldKey{}, age).Next(update)
}

// endsBeforeHistory reports whether the message would be handled by a route
// registered before chatHistory: a command for this bot other than the
// user-facing ones registered after it (admin UI commands, /stats, /reset,
// unknown commands), an admin's chat selection, or an admin reply the input
// route consumes.
func (b *Bot) endsBeforeHistory(ctx *th.Context, update t.Update) bool {
	message := update.Message

	if b.commandForThisBot()(ctx, update) {
		matches := th.CommandRegexp.FindStringSubmatch(message.Text)
		if !isRecordedCommand(matches[th.CommandMatchCmdGroup]) {
			return true
		}
	}

	if b.adminUI == nil {
		return false
	}

	return (message.ChatShared != nil && b.isAdminDM(message)) || b.adminUI.IsAdminInput(*message)
}

// isRecordedCommand reports whether a command name (without slash) is one of
// the user-facing commands registered after chatHistory.
func isRecordedCommand(name string) bool {
	switch strings.ToLower(name) {
	case "start", "help", "summarize", "s":
		return true
	default:
		return false
	}
}

// warnFutureDate logs a message date further in the future than the age (or
// futureDateToleranceWhenOff when the rule is off) as probable clock skew, at
// most once per futureDateWarnInterval.
func (b *Bot) warnFutureDate(ctx *th.Context, age, limit time.Duration, enabled bool) {
	tolerance := limit
	if !enabled {
		tolerance = futureDateToleranceWhenOff
	}
	if -age <= tolerance {
		return
	}

	now := time.Now()
	last := b.futureDateWarnedAt.Load()
	if last != 0 && now.Sub(time.Unix(0, last)) < futureDateWarnInterval {
		return
	}
	if !b.futureDateWarnedAt.CompareAndSwap(last, now.UnixNano()) {
		return
	}

	b.handlerLogger(ctx).Warn("message date is in the future, check the clock", "ahead", (-age).Round(time.Second))
}

// OldMessagesSkipped is how many old messages answerableMessage stopped since
// start.
func (b *Bot) OldMessagesSkipped() int64 {
	return b.oldMessagesSkipped.Load()
}

// OnHistoryCommitted is the write outbox's commit callback (outbox.CommitFunc):
// once a queued bot message with a real Telegram ID is stored, the reactions
// held for it are applied, under one bounded deadline for the whole replay. It
// runs on the outbox flush worker. Other messages are ignored.
func (b *Bot) OnHistoryCommitted(ctx context.Context, scope state.ConversationScope, msg state.Message) {
	if !msg.IsMe || msg.MessageID <= 0 {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, historyCommitReplayTimeout)
	defer cancel()

	b.replayPendingReactions(ctx, scope.ChatID, msg.MessageID)
}

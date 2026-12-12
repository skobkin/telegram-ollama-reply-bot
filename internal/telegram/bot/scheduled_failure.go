package bot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/reminders"

	t "github.com/mymmrac/telego"
	"github.com/mymmrac/telego/telegoapi"
	th "github.com/mymmrac/telego/telegohandler"
	tu "github.com/mymmrac/telego/telegoutil"
)

const (
	// scheduledRetryPrefix starts the callback data of a failure notice's Retry
	// button: "sched:retry:<task id>:<failure stamp>". The stamp is
	// "<unix seconds>.<failed count>" of the failed run's outcome, which is what
	// ties a button to the failure it was posted for. The store keeps times to
	// the second, so the seconds alone could not tell two failures of one second
	// apart; the task's failed counter, which every failure raises, does. The
	// data stays far below Telegram's 64-byte limit (an ID is "rem_" and 16 hex
	// digits, the stamp about 17 characters).
	scheduledRetryPrefix = "sched:retry:"
	// scheduledRetryAckWindow is how long the Retry handler waits for the run
	// to refuse or finish before it answers the button press: a refusal comes at
	// once, a run takes as long as the model does, and the press must not hang
	// on it.
	scheduledRetryAckWindow = 2 * time.Second
	scheduledRetryLabel     = "Retry"
)

// Toasts of the Retry button. None carries an error text or task content.
const (
	toastRetryStale     = "This retry is no longer available."
	toastRetryForbidden = "Only the task's creator or an admin can retry it."
	toastRetryStarted   = "Retrying the task…"
	toastRetryDone      = "The task ran again."
	toastRetryFailed    = "The retry failed."
	toastRetryBusy      = "This task is already running."
	toastRetryDenied    = "The bot is not allowed to work in this chat."
	toastRetryDisabled  = "Scheduled tasks are turned off in this chat."
	toastRetryPaused    = "The conversation history is unavailable right now. Try again later."
	toastRetryStopping  = "The bot is shutting down. Try again later."
	toastRetryError     = "The retry could not be started."
)

// ScheduledTasks is what the failure notice and its Retry button need of the
// scheduler.
type ScheduledTasks interface {
	// AdminGet reads a scheduled item of any state.
	AdminGet(ctx context.Context, id string) (reminders.Reminder, error)
	// CanManage reports whether the user created the item or is a bot admin.
	CanManage(item reminders.Reminder, userID int64) bool
	// RunNow runs a task once outside its schedule and waits for the result.
	RunNow(ctx context.Context, id string, actorID int64) (reminders.RunResult, error)
}

// SetScheduledTasks connects the Retry button to the scheduler. It must be
// called before Run.
func (b *Bot) SetScheduledTasks(tasks ScheduledTasks) {
	b.scheduledTasks = tasks
}

// failureNotifier is the contract the bot fulfils for the scheduler.
var _ reminders.FailureNotifier = (*Bot)(nil)

// NotifyTaskFailure posts the failure notice of a scheduled task run to the
// task's chat and topic (reminders.FailureNotifier): no reply, no error text,
// and a Retry button. The scheduler calls it for every failed run, a retry and
// an admin's run-now included, so the handler of the button posts none itself.
func (b *Bot) NotifyTaskFailure(ctx context.Context, result reminders.RunResult) {
	task := result.Task
	logger := b.loggerFromContext(ctx).With("task_id", task.ID, "chat_id", task.Scope.ChatID, "topic_id", task.Scope.TopicID)

	params := tu.Message(tu.ID(task.Scope.ChatID), scheduledFailureText(result))
	if task.Scope.TopicID != 0 {
		params.MessageThreadID = task.Scope.TopicID
	}
	params.ReplyMarkup = scheduledRetryKeyboard(scheduledRetryData(task))

	if _, err := b.sendMessage(ctx, params); err != nil {
		// The failure is already counted; the notice is a courtesy.
		if chatRefusedNotice(err) {
			// The bot was removed from the chat, or the chat is gone: nothing
			// the operator can act on, so no Sentry issue.
			logger.Warn("telegram refused the scheduled task failure notice", "error", err)

			return
		}
		b.reportError(logger, "cannot post the scheduled task failure notice", err)
	}
}

// chatRefusedNotice reports whether Telegram refused a message because the bot
// cannot write to the chat any more: it was removed or blocked (403) or the
// chat does not exist (400 "chat not found").
func chatRefusedNotice(err error) bool {
	var apiErr *telegoapi.Error
	if !errors.As(err, &apiErr) {
		return false
	}

	return apiErr.ErrorCode == 403 ||
		(apiErr.ErrorCode == 400 && strings.Contains(strings.ToLower(apiErr.Description), "chat not found"))
}

// scheduledFailureText is the notice: the task's title, when it runs next or
// that it was paused, and nothing about what went wrong.
func scheduledFailureText(result reminders.RunResult) string {
	task := result.Task
	title := task.Title
	if title == "" {
		title = task.Text
	}
	// The title is already cleaned of control characters, so plain quotes do:
	// %q would escape a quote or backslash in it.
	text := fmt.Sprintf(`%sScheduled task "%s" failed.`, scheduledReplyPrefix, title)

	switch {
	case result.AutoPaused:
		text += fmt.Sprintf(" The task is paused after %d failures.", task.ConsecutiveFailures)
	case !result.NextRun.IsZero():
		text += " Next run: " + formatNextRun(result.NextRun, task.Schedule.Timezone) + "."
	}

	return text
}

// formatNextRun renders a run time in the task's own time zone (UTC when the
// zone is unknown), so the notice says the time the creator asked for.
func formatNextRun(at time.Time, timezone string) string {
	location := time.UTC
	if loaded, err := time.LoadLocation(timezone); err == nil && timezone != "" {
		location = loaded
	}

	return at.In(location).Format("2006-01-02 15:04 MST")
}

func scheduledRetryData(task reminders.Reminder) string {
	return scheduledRetryPrefix + task.ID + ":" + failureStamp(task)
}

// failureStamp identifies the failed run a notice was posted for:
// "<unix seconds>.<failed count>", the second its outcome was recorded in and
// the number of failures the task has had by then. The store keeps seconds, so
// a stamp built from a fraction would never match what is read back; the
// counter keeps two failures of the same second apart. "0.0" when no outcome is
// recorded.
func failureStamp(task reminders.Reminder) string {
	var seconds int64
	if !task.LastOutcomeAt.IsZero() {
		seconds = task.LastOutcomeAt.Unix()
	}

	return strconv.FormatInt(seconds, 10) + "." + strconv.Itoa(task.Counters.Failed)
}

func scheduledRetryKeyboard(data string) *t.InlineKeyboardMarkup {
	return tu.InlineKeyboard(tu.InlineKeyboardRow(tu.InlineKeyboardButton(scheduledRetryLabel).WithCallbackData(data)))
}

// parseScheduledRetry splits the callback data of a Retry button.
func parseScheduledRetry(data string) (taskID, stamp string, ok bool) {
	rest, found := strings.CutPrefix(data, scheduledRetryPrefix)
	if !found {
		return "", "", false
	}
	id, stamp, found := strings.Cut(rest, ":")
	if !found || id == "" {
		return "", "", false
	}
	seconds, count, found := strings.Cut(stamp, ".")
	if !found {
		return "", "", false
	}
	if _, err := strconv.ParseInt(seconds, 10, 64); err != nil {
		return "", "", false
	}
	if _, err := strconv.ParseUint(count, 10, 32); err != nil {
		return "", "", false
	}

	return id, stamp, true
}

// retryRun is what RunNow answered a retry with.
type retryRun struct {
	result reminders.RunResult
	err    error
}

// scheduledRetryHandler serves the Retry button; it answers every press once,
// with a toast. accessGate only looks at messages and lets callbacks through,
// so the access policy is checked here: in a chat the bot is not allowed to
// work in, the press gets an empty toast and nothing else happens (the bot
// stays silent there, as for any other update).
func (b *Bot) scheduledRetryHandler(ctx *th.Context, query t.CallbackQuery) error {
	reqCtx := b.handlerContext(ctx)

	var toast string
	if allowed, err := b.retryChatAllowed(reqCtx, query); err != nil {
		b.loggerFromContext(reqCtx).Warn("cannot check the access policy for a scheduled task retry", "error", err)
		toast = toastRetryError
	} else if allowed {
		toast = b.retryScheduledTask(reqCtx, query)
	}

	if err := b.api.AnswerCallbackQuery(reqCtx, &t.AnswerCallbackQueryParams{CallbackQueryID: query.ID, Text: toast}); err != nil {
		b.loggerFromContext(reqCtx).Debug("cannot answer the scheduled task retry press", "error", err)
	}

	return nil
}

// retryChatAllowed applies the access policy to the chat of the notice a press
// came from, as accessGate does for messages. A press without a message has no
// chat to judge and is left to retryScheduledTask, which calls it stale.
func (b *Bot) retryChatAllowed(ctx context.Context, query t.CallbackQuery) (bool, error) {
	if b.admin == nil || query.Message == nil {
		return true, nil
	}

	chat := query.Message.GetChat()
	isAdminDM := chat.Type == t.ChatTypePrivate && slices.Contains(b.cfg.AdminIDs, query.From.ID)

	allowed, err := b.admin.ShouldAllowChat(ctx, chat.ID, isAdminDM)
	if err == nil && !allowed {
		b.loggerFromContext(ctx).Info("ignoring a scheduled task retry from a non-whitelisted chat", "chat_id", chat.ID)
	}

	return allowed, err
}

// retryScheduledTask validates a Retry press and starts the retry. It returns
// the toast for the user. A press is honoured only when it comes from the
// task's own chat, for the failure its notice reported (a button of an older
// notice, or of a failure a later run replaced, is stale), and from the task's
// creator or a bot admin. The button is removed before the run starts, and put
// back when the run is refused for a reason that may pass.
func (b *Bot) retryScheduledTask(ctx context.Context, query t.CallbackQuery) string {
	taskID, stamp, ok := parseScheduledRetry(query.Data)
	if !ok || query.Message == nil || b.scheduledTasks == nil {
		return toastRetryStale
	}
	chatID := query.Message.GetChat().ID
	logger := b.loggerFromContext(ctx).With("task_id", taskID, "chat_id", chatID)

	task, err := b.scheduledTasks.AdminGet(ctx, taskID)
	switch {
	case errors.Is(err, reminders.ErrReminderNotFound):
		return toastRetryStale
	case err != nil:
		logger.Warn("cannot read the scheduled task for a retry", "error", err)

		return toastRetryError
	}
	if task.Kind.OrDefault() != reminders.KindTask || task.Scope.ChatID != chatID || !task.State.Live() ||
		task.LastOutcome != reminders.OutcomeFailed || failureStamp(task) != stamp {
		return toastRetryStale
	}
	if !b.scheduledTasks.CanManage(task, query.From.ID) {
		return toastRetryForbidden
	}

	b.setNoticeKeyboard(ctx, query, nil)

	done := make(chan retryRun, 1)
	// The run belongs to the scheduler, not to this handler: RunNow's context
	// only bounds the wait, and ends with the bot. It carries the Telegram
	// source so the run is audited as started from here, by the presser.
	runCtx := audit.WithSource(b.ctx, audit.SourceTelegram)
	go func() {
		result, err := b.scheduledTasks.RunNow(runCtx, taskID, query.From.ID)
		done <- retryRun{result, err}
	}()

	window := b.scheduledRetryWindow
	if window <= 0 {
		window = scheduledRetryAckWindow
	}
	timer := time.NewTimer(window)
	defer timer.Stop()

	select {
	case finished := <-done:
		if finished.err != nil {
			return b.refuseRetry(ctx, query, finished.err)
		}
		if finished.result.Failed() {
			return toastRetryFailed
		}

		return toastRetryDone
	case <-timer.C:
		logger.Info("scheduled task retry started")
		// The press is answered, but a refusal may still come (the run was
		// not taken at all): the button then goes back, on the bot's own
		// context as this handler's ends with the press.
		go b.restoreAfterLateRefusal(query, done)

		return toastRetryStarted
	}
}

// restoreAfterLateRefusal waits for a retry that outlasted the answer window
// and, when it turns out to have been refused for a reason that may pass, gives
// the notice its button back. A run that happened needs nothing.
func (b *Bot) restoreAfterLateRefusal(query t.CallbackQuery, done <-chan retryRun) {
	finished := <-done
	if finished.err != nil {
		b.refuseRetry(b.ctx, query, finished.err)
	}
}

// refuseRetry turns a refused or abandoned RunNow into a toast. A refusal that
// may pass (tasks switched off, history paused, a stopping scheduler) gives the
// button back; a task that is busy keeps it removed, as another run is under
// way, and one that is gone has nothing to retry.
func (b *Bot) refuseRetry(ctx context.Context, query t.CallbackQuery, err error) string {
	switch {
	case errors.Is(err, reminders.ErrTaskBusy):
		return toastRetryBusy
	case errors.Is(err, reminders.ErrReminderNotFound), errors.Is(err, reminders.ErrNotATask):
		return toastRetryStale
	}

	b.setNoticeKeyboard(ctx, query, scheduledRetryKeyboard(query.Data))

	switch {
	case errors.Is(err, reminders.ErrTaskNotAllowed):
		return toastRetryDenied
	case errors.Is(err, reminders.ErrTasksDisabled):
		return toastRetryDisabled
	case errors.Is(err, reminders.ErrHistoryPaused):
		return toastRetryPaused
	case errors.Is(err, reminders.ErrServiceStopping), errors.Is(err, context.Canceled):
		return toastRetryStopping
	default:
		b.loggerFromContext(ctx).Warn("scheduled task retry refused", "error", err)

		return toastRetryError
	}
}

// setNoticeKeyboard replaces the keyboard of the notice a press came from; nil
// removes it. A failure is only logged: the in-flight guard and the failure
// stamp, not the button, keep a press from running a task twice.
func (b *Bot) setNoticeKeyboard(ctx context.Context, query t.CallbackQuery, keyboard *t.InlineKeyboardMarkup) {
	if keyboard == nil {
		keyboard = &t.InlineKeyboardMarkup{InlineKeyboard: [][]t.InlineKeyboardButton{}}
	}
	_, err := b.api.EditMessageReplyMarkup(ctx, &t.EditMessageReplyMarkupParams{
		ChatID:      tu.ID(query.Message.GetChat().ID),
		MessageID:   query.Message.GetMessageID(),
		ReplyMarkup: keyboard,
	})
	if err != nil {
		b.loggerFromContext(ctx).Debug("cannot change the keyboard of the failure notice", "error", err)
	}
}

package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/telegram/bot"
)

// schedulerJoinMargin is added to the scheduler's drain timeout when the
// shutdown waits for it: Run bounds its own wait for in-flight task runs, so
// the margin only covers the return path.
const schedulerJoinMargin = 2 * time.Second

// historyPaused tells the scheduler that the retained history is unavailable
// while the source the update gate follows is not available (the remote
// backend is down): nothing may answer from partial history, so a due task is
// deferred, not run and not counted as failed. The memory backend is always
// available.
type historyPaused struct{ source state.AvailabilitySource }

func (g historyPaused) Paused() bool {
	return g.source != nil && g.source.Status().State != state.Available
}

// taskSettings answers the scheduler's per-chat questions from the current
// runtime settings, so a change in the admin UI applies to the next run.
type taskSettings struct{ admin *adminconfig.Service }

func (s taskSettings) ScheduledTasksEnabled(ctx context.Context, chatID int64) (bool, error) {
	resolved, err := s.admin.ResolveChatConfig(ctx, chatID)
	if err != nil {
		return false, fmt.Errorf("resolve chat config: %w", err)
	}

	return resolved.ScheduledTasksEnabled, nil
}

func (s taskSettings) ScheduledTasksPauseAfterFailures(ctx context.Context, chatID int64) (int, error) {
	resolved, err := s.admin.ResolveChatConfig(ctx, chatID)
	if err != nil {
		return 0, fmt.Errorf("resolve chat config: %w", err)
	}

	return resolved.Runtime.ScheduledTasksPauseAfterFailures, nil
}

// scheduledTaskBot is what the scheduler needs of the bot: the runner, the
// failure notice with its Retry button, and the shutdown wait for in-flight
// runs, aligned with the bot's own drain window.
type scheduledTaskBot interface {
	reminders.TaskRunner
	reminders.FailureNotifier
	SetScheduledTasks(tasks bot.ScheduledTasks)
	DrainTimeout() time.Duration
}

// attachScheduledTasks connects the scheduler (which started before the bot
// existed) to the bot: the runner, the history gate and the settings it reads,
// the drain window of in-flight runs, and the failure notice, whose Retry
// button the bot serves through the scheduler.
func attachScheduledTasks(service *reminders.Service, taskBot scheduledTaskBot, history state.AvailabilitySource, admin *adminconfig.Service) {
	service.SetTaskDrainTimeout(taskBot.DrainTimeout())
	service.AttachTaskGates(historyPaused{source: history}, taskSettings{admin: admin})
	// The button's handler first, so a notice never reaches a chat before the
	// bot can answer its button.
	taskBot.SetScheduledTasks(service)
	service.AttachFailureNotifier(taskBot)
	service.AttachTaskRunner(taskBot)
}

// schedulerRunning is the part of the scheduler the shutdown reports on.
type schedulerRunning interface{ RunningTasks() int }

// joinScheduler waits for the scheduler's Run to return, which is after its
// in-flight task runs ended, for at most the drain timeout plus a margin. The
// runs use the bot, the previews and the stores, so they must be joined while
// those are alive. When a run outlives that, the shutdown goes on: the run
// finishes on its own and sees closing stores. onGiveUp (may be nil) is called
// then, so the bot reads the closed-store errors of such a run as the
// shutdown's, as for update handlers that outlive their drain. Usually Run has
// returned by then, as it bounds its own wait by the same drain timeout (and
// logs the runs it left), so its return alone does not mean the runs ended. A
// scheduler that does not return at all is reported here (a count only).
func joinScheduler(done <-chan struct{}, scheduler schedulerRunning, drain time.Duration, logger *slog.Logger, onGiveUp func()) {
	timer := time.NewTimer(drain + schedulerJoinMargin)
	defer timer.Stop()

	select {
	case <-done:
		if scheduler.RunningTasks() > 0 && onGiveUp != nil {
			onGiveUp()
		}
	case <-timer.C:
		if onGiveUp != nil {
			onGiveUp()
		}
		logger.Warn("scheduled task runs still in flight after the shutdown deadline", "running", scheduler.RunningTasks(), "deadline", drain)
	}
}

package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"telegram-ollama-reply-bot/internal/reminders"
)

// scheduleRunWait is how long the page waits for a manual run before it
// answers. The run is synchronous but belongs to the scheduler, not to the
// request: when the wait ends first the run carries on and records itself, and
// the chat gets the failure notice if it fails.
const scheduleRunWait = 5 * time.Second

// handleScheduleRun runs a task now (the confirmed POST of the run action). The
// page reports that the run was started or why it was refused, never how it
// went: the result is in the chat, which gets a failure notice with a Retry
// button when the run fails (the scheduler's failure notifier posts it, for
// every failed run whoever started it). The run is recorded as schedule.run
// with this administrator and the web source (RunNow does it, from the
// request's context).
func (s *Server) handleScheduleRun(w http.ResponseWriter, r *http.Request, id string, back scheduleFilter) {
	wait := s.runWait
	if wait <= 0 {
		wait = scheduleRunWait
	}

	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()

	_, err := s.deps.Schedule.RunNow(ctx, id, adminID(r))

	if errors.Is(err, reminders.ErrReminderNotFound) {
		s.scheduleNotFound(w, r)

		return
	}

	if text, refused := scheduleRunRefusal(err); refused {
		s.scheduleBackTo(w, r, back, Flash{Kind: "warn", Text: text})

		return
	}

	started := err == nil || errors.Is(err, reminders.ErrRunInProgress)

	switch {
	case started:
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		// The wait ended before the run was accepted: nothing was started.
		s.scheduleBackTo(w, r, back, Flash{Kind: "warn", Text: "The run could not be started. Nothing was changed; try again."})

		return
	default:
		s.scheduleFailed(w, r, actionRun, err)

		return
	}

	s.logger.Info("web schedule action", "action", actionRun, "reminder_id", id)
	s.scheduleBackTo(w, r, back, Flash{Kind: "ok", Text: "The task run was started. Its message appears in the chat; if the run fails, the chat gets a failure notice with a Retry button."})
}

// scheduleRunRefusal turns the refusals of RunNow into a message; refused is
// false for anything else (success, a run still going, an internal error).
func scheduleRunRefusal(err error) (text string, refused bool) {
	switch {
	case errors.Is(err, reminders.ErrNotATask):
		return "Only scheduled tasks can be run now.", true
	case errors.Is(err, reminders.ErrTaskBusy):
		return "The task is already running. Nothing was started.", true
	case errors.Is(err, reminders.ErrTaskNotAllowed):
		return "The access policy does not allow the bot to work in that chat, so the task was not run.", true
	case errors.Is(err, reminders.ErrTasksDisabled):
		return "Scheduled tasks are turned off for that chat, so the task was not run.", true
	case errors.Is(err, reminders.ErrHistoryPaused):
		return "The conversation history is unavailable right now, so the task was not run. Try again later.", true
	case errors.Is(err, reminders.ErrServiceStopping):
		return "The bot is shutting down, so the task was not run.", true
	case errors.Is(err, reminders.ErrTaskRunnerUnavailable):
		return "The bot is not ready to run tasks yet. Try again in a moment.", true
	case errors.Is(err, reminders.ErrReminderBusy):
		return "The scheduler is busy right now. Nothing was started; try again in a moment.", true
	default:
		return "", false
	}
}

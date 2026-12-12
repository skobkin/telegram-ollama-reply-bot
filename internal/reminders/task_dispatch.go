package reminders

import (
	"context"
	"fmt"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// RunTrigger says why a scheduled task is running. The runner may frame the
// turn differently (a manual run is not a scheduled occurrence).
type RunTrigger string

const (
	// RunTriggerSchedule is a run started by the scheduler for a due occurrence.
	RunTriggerSchedule RunTrigger = "schedule"
	// RunTriggerManual is a run started by RunNow outside the schedule: an
	// admin's run-now and the Retry button of a failure notice. Its occurrence
	// is the moment it was started.
	RunTriggerManual RunTrigger = "manual"
)

// TaskRunner runs the stored prompt of a scheduled task as a model turn in the
// task's chat and topic. The bot implements it and is attached late, because
// the scheduler starts before the bot exists (see AttachTaskRunner).
//
// task is a copy taken when the run was dispatched: its LastRunAt is the
// previous run, and its Prompt is never to be logged. occurrence is the due
// time being served: the latest missed one after downtime, never a backlog.
// The runner bounds the run itself (the scheduled_task_timeout setting); the
// service only adds a generous backstop. It returns OutcomeDelivered when it
// posted a message and OutcomeSilent when the model chose to say nothing; any
// error, a timeout included, is a failed run and must carry no prompt text.
type TaskRunner interface {
	RunScheduledTask(ctx context.Context, task Reminder, occurrence time.Time, trigger RunTrigger) (Outcome, error)
}

// HistoryGate tells whether the retained conversation history is unavailable
// (the remote history backend is down). A scheduled run needs the history, and
// nothing may answer from partial history, so while Paused reports true the
// scheduler defers every task instead of running or skipping it (D20a).
type HistoryGate interface {
	Paused() bool
}

// TaskSettings resolves the runtime settings the scheduler reads for a task
// when an occurrence fires or its outcome is recorded; the app answers them
// from the current runtime settings, so a change applies at once. An error is
// a transient lookup failure: a dispatch stays pending and is retried later,
// a failed pause-limit lookup only skips the auto-pause for that failure.
type TaskSettings interface {
	// ScheduledTasksEnabled is the scheduled-tasks switch of the chat (the
	// global default and the per-chat override).
	ScheduledTasksEnabled(ctx context.Context, chatID int64) (bool, error)
	// ScheduledTasksPauseAfterFailures is the number of consecutive failed runs
	// that pauses a task; 0 (or less) means never.
	ScheduledTasksPauseAfterFailures(ctx context.Context, chatID int64) (int, error)
}

const (
	// taskDeferInterval spaces the re-checks of a task whose dispatch is
	// deferred (no runner attached yet, history paused). The deferral is held
	// in nextAttempt, so nextWait sleeps until then instead of spinning on the
	// overdue task, and the history gate is polled at this interval.
	taskDeferInterval = 30 * time.Second
	// taskRunBackstop ends a run whose runner ignored its own timeout. It is
	// the largest value of the scheduled_task_timeout setting plus a margin, so
	// the runner's own timeout always fires first. Shutdown waits for in-flight
	// runs, so a run must not be able to outlive it forever.
	taskRunBackstop = adminconfig.MaxScheduledTaskTimeout + 5*time.Minute
	// taskRecordTimeout bounds recording a finished run: the wait for the write
	// lock (a reminder delivery may hold it for up to reminderDeliveryTimeout)
	// plus the store writes. It is detached from the shutdown cancellation: the
	// run has already happened.
	taskRecordTimeout = time.Minute
	// taskDisabledBackoff spaces the re-checks of a one-shot task that is kept
	// pending because tasks are disabled for its chat.
	taskDisabledBackoff = 15 * time.Minute
	// taskDeferLogInterval rate-limits the debug line that explains why due
	// tasks are deferred, so a forgotten attach is visible without a log line
	// every taskDeferInterval.
	taskDeferLogInterval = 5 * time.Minute
	// taskDrainTimeout is how long Run waits for in-flight task runs once it is
	// asked to stop, unless SetTaskDrainTimeout says otherwise.
	taskDrainTimeout = 30 * time.Second
)

// AttachTaskRunner wires the runner of scheduled tasks. It is safe to call
// while the scheduler is running. Until a runner is attached (or after nil
// detaches it) due tasks are deferred, not failed: they keep their occurrence
// and are dispatched once a runner is there.
func (s *Service) AttachTaskRunner(runner TaskRunner) {
	s.mu.Lock()
	s.taskRunner = runner
	s.mu.Unlock()
	s.signalWake()
}

// AttachTaskGates wires the history gate and the per-chat switch consulted
// before a task is dispatched. A nil gate never pauses; a nil settings counts
// tasks as enabled. Like AttachTaskRunner it can be called while running.
func (s *Service) AttachTaskGates(gate HistoryGate, settings TaskSettings) {
	s.mu.Lock()
	s.historyGate = gate
	s.taskSettings = settings
	s.mu.Unlock()
	s.signalWake()
}

// RunningTasks reports how many task runs are in flight (claimed and not yet
// settled). The app joins the runs through the scheduler's own Run, which waits
// for them for the task drain window; the count is only what the shutdown log
// lines report when a run outlives it.
func (s *Service) RunningTasks() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.inFlight)
}

// SetTaskDrainTimeout sets how long Run waits for in-flight task runs after it
// is asked to stop; it is set once at wiring time (the app passes its shutdown
// drain window) and, past it, Run returns while the runs finish on their own.
// A non-positive value keeps the default.
func (s *Service) SetTaskDrainTimeout(d time.Duration) {
	if d <= 0 {
		return
	}
	s.mu.Lock()
	s.drainTimeout = d
	s.mu.Unlock()
}

// dispatchable is the scheduler's single predicate (D8a): an item the scheduler
// may wait for or deliver is active and, for a task, not already running. The
// caller holds mu.
func (s *Service) dispatchable(r Reminder) bool {
	if !schedulable(r) {
		return false
	}
	_, running := s.inFlight[r.ID]

	return !running
}

// runInfo describes a run in flight: why it started and what the scheduler
// must do about the task when it ends.
type runInfo struct {
	trigger RunTrigger
	// finalOccurrence marks the dispatch of a one-shot task: the occurrence was
	// consumed at dispatch (the task is done), so a failed or interrupted run
	// reopens it.
	finalOccurrence bool
	// removed is set when the one-shot task was removed while its run was in
	// flight (the creator through the tool, or an admin): the removal wins, so
	// a failed or interrupted run does not reopen it and posts no failure
	// notice. It is written under the write lock and mu, and read under the
	// write lock when the run settles.
	removed bool
	// fromFailed marks a manual run of a failed one-shot task, which a success
	// completes.
	fromFailed bool
}

// endRun clears the in-flight mark and wakes the scheduler, whose wait may
// have been computed without the task.
func (s *Service) endRun(taskID string) {
	s.mu.Lock()
	delete(s.inFlight, taskID)
	s.mu.Unlock()
	s.signalWake()
}

// deferTask postpones a due task without advancing or counting it: no runner is
// attached yet, or history is paused. The re-check waits taskDeferInterval. One
// debug line per taskDeferLogInterval says why, so a forgotten attach shows.
func (s *Service) deferTask(task Reminder, reason string) {
	s.mu.Lock()
	now := s.now()
	s.nextAttempt[task.ID] = now.Add(taskDeferInterval)
	explain := s.lastDeferLog.IsZero() || now.Sub(s.lastDeferLog) >= taskDeferLogInterval
	if explain {
		s.lastDeferLog = now
	}
	s.mu.Unlock()

	if explain {
		s.logger.Debug("scheduled task dispatch deferred",
			"reason", reason, "task_id", task.ID, "chat_id", task.Scope.ChatID, "topic_id", task.Scope.TopicID)
	}
}

// dispatchTask handles one due task. The caller holds the write lock and has
// verified that the task is dispatchable and due. The scheduler's part is
// short and synchronous: gates, the access and switch checks, advancing the
// occurrence. The run itself goes to a goroutine, so a slow task never delays
// a reminder due at the same time. ctx is the scheduler's context; it ending
// is what interrupts a run (see runTask).
func (s *Service) dispatchTask(ctx context.Context, task Reminder) error {
	s.mu.Lock()
	runner, gate, settings := s.taskRunner, s.historyGate, s.taskSettings
	s.mu.Unlock()

	if runner == nil {
		s.deferTask(task, "no task runner attached")

		return nil
	}
	if gate != nil && gate.Paused() {
		s.deferTask(task, "history paused")

		return nil
	}

	now := s.now()
	occurrence, nextDue, active, err := computeDeliveryWindow(task, now)
	if err != nil {
		// A schedule that cannot be computed would be retried in a tight loop.
		s.deferRetry(task.ID)

		return err
	}

	checkCtx, cancel := context.WithTimeout(ctx, s.deliveryTimeout)
	defer cancel()

	skip, err := s.taskSkip(checkCtx, task, settings)
	if err != nil {
		s.deferRetry(task.ID)

		return err
	}
	if skip == OutcomeSkippedDisabled && !active {
		// A one-shot has no later occurrence: skipping it would lose the task, so
		// it stays pending until tasks are enabled again.
		s.holdOneShot(ctx, task)

		return nil
	}
	if skip != "" {
		return s.skipOccurrence(ctx, task, nextDue, active, skip)
	}

	info := runInfo{trigger: RunTriggerSchedule, finalOccurrence: !active}
	if err := s.advanceTask(ctx, task, nextDue, active, &info); err != nil {
		s.deferRetry(task.ID)

		return fmt.Errorf("advance task: %w", err)
	}

	s.taskRuns.Add(1)
	go s.runTask(ctx, runner, task, occurrence, info, nil)

	return nil
}

// holdOneShot keeps a due one-shot task that cannot run because tasks are
// disabled for its chat: it stays active and is looked at again after
// taskDisabledBackoff. The skip is counted once per occurrence: a one-shot has
// exactly one, so it is counted only when the last outcome is not already
// skipped_disabled (which also holds across restarts).
func (s *Service) holdOneShot(ctx context.Context, task Reminder) {
	s.mu.Lock()
	s.nextAttempt[task.ID] = s.now().Add(taskDisabledBackoff)
	s.mu.Unlock()

	if task.LastOutcome == OutcomeSkippedDisabled {
		return
	}
	s.logger.Warn("scheduled task occurrence skipped",
		"task_id", task.ID, "chat_id", task.Scope.ChatID, "topic_id", task.Scope.TopicID, "outcome", OutcomeSkippedDisabled, "kept_pending", true)
	s.countOutcome(ctx, task.ID, OutcomeSkippedDisabled)
}

// taskSkip decides whether the occurrence is skipped instead of run: the
// access policy denies the chat, or tasks are disabled for it. It returns the
// outcome to count, empty when the task may run. An error is a transient lookup
// failure and leaves the occurrence pending. Access is checked first, so a
// denied chat never learns anything about its task settings.
func (s *Service) taskSkip(ctx context.Context, task Reminder, settings TaskSettings) (Outcome, error) {
	if s.canDeliver != nil {
		allowed, err := s.canDeliver(ctx, task.Scope.ChatID)
		if err != nil {
			return "", fmt.Errorf("access check: %w", err)
		}
		if !allowed {
			return OutcomeSkippedAccess, nil
		}
	}
	if settings != nil {
		enabled, err := settings.ScheduledTasksEnabled(ctx, task.Scope.ChatID)
		if err != nil {
			return "", fmt.Errorf("scheduled tasks setting: %w", err)
		}
		if !enabled {
			return OutcomeSkippedDisabled, nil
		}
	}

	return "", nil
}

// skipOccurrence advances past an occurrence that is not run and counts why.
func (s *Service) skipOccurrence(ctx context.Context, task Reminder, nextDue time.Time, active bool, outcome Outcome) error {
	if err := s.advanceTask(ctx, task, nextDue, active, nil); err != nil {
		s.deferRetry(task.ID)

		return fmt.Errorf("advance task: %w", err)
	}
	s.logger.Warn("scheduled task occurrence skipped",
		"task_id", task.ID, "chat_id", task.Scope.ChatID, "topic_id", task.Scope.TopicID, "outcome", outcome)
	s.countOutcome(ctx, task.ID, outcome)

	return nil
}

// advanceTask moves a task past the occurrence being handled, before anything
// runs, so each occurrence is dispatched at most once (a crash mid-run does not
// replay it): a recurring task is stored with its next due time, a one-shot is
// completed. Unlike a reminder's delivery it leaves last_delivered_at alone, as
// a task is not "delivered" until its run says so. With a run the task is
// marked in flight under mu together with the in-memory update, so it is never
// schedulable in between; a skip (nil run) leaves it unmarked. The caller holds
// the write lock, so the in-memory copy it was given is current. The write uses
// the caller's context: it is local and must not fail merely because of the
// access check's budget.
func (s *Service) advanceTask(ctx context.Context, task Reminder, nextDue time.Time, active bool, run *runInfo) error {
	if active {
		if err := s.store.SetReminderState(ctx, task.ID, StateActive, nextDue); err != nil {
			return err
		}
	} else if err := s.store.CancelReminder(ctx, task.ID); err != nil {
		return err
	}

	s.mu.Lock()
	delete(s.nextAttempt, task.ID)
	if active {
		task.NextDueAt = nextDue
		task.State = StateActive
		task.UpdatedAt = s.now()
		s.reminders[task.ID] = task
	} else {
		delete(s.reminders, task.ID)
	}
	if run != nil {
		s.inFlight[task.ID] = *run
	}
	s.mu.Unlock()
	s.signalWake()

	return nil
}

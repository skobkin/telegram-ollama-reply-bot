package reminders

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
)

var (
	// ErrNotATask rejects RunNow for an item that is a reminder.
	ErrNotATask = errors.New("scheduled item is not a task")
	// ErrTaskBusy reports that the task is already running (a scheduled run, or
	// another manual one): the in-flight guard lets one run of a task at a time.
	ErrTaskBusy = errors.New("scheduled task is already running")
	// ErrServiceStopping reports that the scheduler is shutting down and takes
	// no new runs.
	ErrServiceStopping = errors.New("scheduler is stopping")
	// ErrTaskRunnerUnavailable reports that no task runner is attached yet.
	ErrTaskRunnerUnavailable = errors.New("no scheduled task runner is attached")
	// ErrHistoryPaused reports that the conversation history is unavailable, so
	// no run may start (nothing answers from partial history).
	ErrHistoryPaused = errors.New("conversation history is unavailable")
	// ErrTaskNotAllowed reports that the access policy denies the task's chat.
	ErrTaskNotAllowed = errors.New("the access policy denies the task's chat")
	// ErrRunInProgress is returned by RunNow and RetryFailed when the caller's
	// context ended while the run they started was still going: the run was
	// accepted and carries on (and records itself), only the wait for its
	// result is over. It wraps the context's error. Any other context error
	// from them means the run was not started.
	ErrRunInProgress = errors.New("scheduled task run is still in progress")
	// ErrTasksDisabled reports that scheduled tasks are disabled for the chat.
	ErrTasksDisabled = errors.New("scheduled tasks are disabled for the chat")
	// ErrRetryStale reports a RetryFailed for a failure that is not the task's
	// last outcome any more: a later run replaced it.
	ErrRetryStale = errors.New("the failed run to retry is no longer the task's last one")
)

// RunResult is what became of one task run, with what the bot needs to compose
// a failure notice. It carries no error text: the notice names the task, says
// when it runs next (or that it does not) and whether it was paused.
type RunResult struct {
	// Task is the task after the run, as stored: the counters include this run,
	// and State tells a task that failed (a one-shot), is paused or completed.
	Task Reminder
	// Outcome is OutcomeDelivered, OutcomeSilent or OutcomeFailed; empty when
	// the run was interrupted.
	Outcome Outcome
	// Interrupted means the run ended because the scheduler is shutting down:
	// nothing was recorded and no notice is due.
	Interrupted bool
	// AutoPaused is set when this failure reached the pause limit (the
	// scheduled_tasks_pause_after_failures setting) and paused the task.
	AutoPaused bool
	// NextRun is the next scheduled run; zero when the task has none (a
	// one-shot, or a task that is paused, failed or done) or when the run could
	// not be recorded (the stored schedule is then unknown).
	NextRun time.Time

	// unretryable is set for a failed one-shot that could not be reopened as
	// failed: a notice would promise a Retry that cannot load the task.
	unretryable bool
}

// Failed reports whether the run failed (and so a notice is due).
func (r RunResult) Failed() bool { return r.Outcome == OutcomeFailed }

// FailureNotifier is told when a task run failed, whoever started it (the
// schedule, a Retry or an admin's run-now), so the bot can post the notice with
// its Retry button. It is the only place a failure notice comes from: RunNow
// returns the same result to a caller that waits, but that caller must not post
// a notice of its own, and a run whose caller gave up is reported all the same.
// It is attached late like the runner and is called after the failure is
// recorded and the task's state has settled, so a Retry pressed at once finds
// the task idle, and outside every lock. A failed one-shot that could not be
// kept for a retry is not reported (there is nothing to retry). The call must
// bound itself and return; it is made on a context detached from shutdown.
type FailureNotifier interface {
	NotifyTaskFailure(ctx context.Context, result RunResult)
}

// AttachFailureNotifier wires the failure notifier. It is safe to call while
// the scheduler is running; nil detaches it.
func (s *Service) AttachFailureNotifier(notifier FailureNotifier) {
	s.mu.Lock()
	s.failureNotifier = notifier
	s.mu.Unlock()
}

// runFault marks a failure the service made up (a panic, an outcome the runner
// may not return) as opposed to an error the runner returned, so shutdown
// interruption is only ever read from the runner's own error.
type runFault struct{ message string }

func (f *runFault) Error() string { return f.message }

// RunNow runs a task once, outside its schedule: its due time and the schedule
// stay as they are. It is the admin's run-now and the Retry of a failure
// notice, and it takes the same in-flight guard as a scheduled run, so it is
// refused (ErrTaskBusy) while the task runs. Reminders are refused (ErrNotATask),
// and so are a chat the access policy denies, a chat with tasks disabled, a
// paused history and a stopping scheduler, each with its own error; nothing is
// counted for a refusal.
//
// The run is bounded by the runner's own timeout and tied to the scheduler's
// lifetime, not to ctx: ctx only bounds the wait for the result, and when it
// ends first the run carries on and records itself. A failed run is also
// reported to the FailureNotifier, which is where the notice comes from: the
// caller uses the result but never posts a notice of its own. A failed one-shot
// that succeeds is completed; a task the scheduler paused after repeated
// failures (Reminder.PausedByFailures) and that succeeds is resumed, its next
// run the first occurrence in the future; an admin's pause is never undone by a
// run. An accepted run by a bot administrator is recorded as schedule.run
// through the optional audit recorder (SetAuditRecorder) with the actor and the
// interface the context carries (audit.WithSource); the actor is deliberately
// not logged here. When ctx ends while the accepted run still goes on, the
// error wraps ErrRunInProgress; a context error without it means nothing was
// started.
func (s *Service) RunNow(ctx context.Context, taskID string, actorID int64) (RunResult, error) {
	return s.runManually(ctx, taskID, actorID, nil)
}

// RetryFailed is RunNow for the Retry of a failure notice: it also requires,
// as part of the claim, that the task's last outcome is still the failure the
// notice reported (stamp, see Reminder.FailureStamp), and refuses with
// ErrRetryStale otherwise. So of two presses of one button, only one runs. A
// busy task answers ErrTaskBusy whatever the stamp, and a refusal leaves the
// stamp good for a later press. The limit: if storing a run's outcome fails,
// the old failure stays the last outcome, so its button can start the task
// again.
func (s *Service) RetryFailed(ctx context.Context, taskID string, actorID int64, stamp string) (RunResult, error) {
	return s.runManually(ctx, taskID, actorID, func(task Reminder) error {
		if task.LastOutcome != OutcomeFailed || task.FailureStamp() != stamp {
			return ErrRetryStale
		}

		return nil
	})
}

// runManually claims and runs a task for RunNow and RetryFailed; require, when
// set, is an extra condition on the task that the claim checks.
func (s *Service) runManually(ctx context.Context, taskID string, actorID int64, require func(Reminder) error) (RunResult, error) {
	if err := s.lockWrite(ctx); err != nil {
		return RunResult{}, err
	}
	task, info, runner, lifecycle, err := s.claimManualRun(ctx, taskID, require)
	if err == nil && slices.Contains(s.adminIDs, actorID) {
		// Recorded once the run is accepted, still under the write lock, so
		// the record follows commit order; a refusal records nothing. Only an
		// administrator's run is an administrative action: the creator who
		// presses Retry on their own task's notice is the owner acting on
		// their own task, like removing it through the model, and is not
		// audited either.
		s.recordAudit(ctx, actorID, audit.ActionScheduleRun, task)
	}
	s.unlockWrite()
	if err != nil {
		return RunResult{}, err
	}

	done := make(chan RunResult, 1)
	go s.runTask(lifecycle, runner, task, s.now(), info, done)

	select {
	case result := <-done:
		return result, nil
	case <-ctx.Done():
		return RunResult{}, fmt.Errorf("waiting for the scheduled task run: %w: %w", ErrRunInProgress, ctx.Err())
	}
}

// claimManualRun validates a manual run and marks the task in flight. The
// caller holds the write lock, which serialises it with dispatchTask, so the
// guard cannot be taken twice. The run goroutine is counted here, under mu and
// before the stopping flag can be set: Run waits for the group only after it
// has set that flag, so the Add never races the Wait.
func (s *Service) claimManualRun(ctx context.Context, taskID string, require func(Reminder) error) (Reminder, runInfo, TaskRunner, context.Context, error) {
	// The idle check comes before the row is read, so that the row of an idle
	// task holds the outcome of its last run. It also comes before the liveness
	// check: a one-shot's row is already done while its run is in flight (the
	// occurrence is consumed at dispatch).
	if s.taskRunning(taskID) {
		return Reminder{}, runInfo{}, nil, nil, ErrTaskBusy
	}
	task, ok, err := s.store.GetReminder(ctx, taskID)
	if err != nil {
		return Reminder{}, runInfo{}, nil, nil, err
	}
	if !ok {
		return Reminder{}, runInfo{}, nil, nil, ErrReminderNotFound
	}
	if !task.State.Live() {
		return Reminder{}, runInfo{}, nil, nil, ErrReminderNotFound
	}
	if task.Kind.OrDefault() != KindTask {
		return Reminder{}, runInfo{}, nil, nil, ErrNotATask
	}
	// Judged on the row just read: a run's outcome is stored before its
	// in-flight mark is cleared.
	if require != nil {
		if err := require(task); err != nil {
			return Reminder{}, runInfo{}, nil, nil, err
		}
	}

	runner, gate, settings, err := s.manualRunGates(taskID)
	if err != nil {
		return Reminder{}, runInfo{}, nil, nil, err
	}
	if gate != nil && gate.Paused() {
		return Reminder{}, runInfo{}, nil, nil, ErrHistoryPaused
	}

	checkCtx, cancel := context.WithTimeout(ctx, s.deliveryTimeout)
	defer cancel()
	skip, err := s.taskSkip(checkCtx, task, settings)
	if err != nil {
		return Reminder{}, runInfo{}, nil, nil, err
	}
	switch skip {
	case OutcomeSkippedAccess:
		return Reminder{}, runInfo{}, nil, nil, ErrTaskNotAllowed
	case OutcomeSkippedDisabled:
		return Reminder{}, runInfo{}, nil, nil, ErrTasksDisabled
	}

	info := runInfo{
		trigger:    RunTriggerManual,
		fromFailed: task.State == StateFailed,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return Reminder{}, runInfo{}, nil, nil, ErrServiceStopping
	}
	if _, running := s.inFlight[taskID]; running {
		return Reminder{}, runInfo{}, nil, nil, ErrTaskBusy
	}
	s.inFlight[taskID] = info
	s.taskRuns.Add(1)

	return task, info, runner, s.lifecycleLocked(), nil
}

// taskRunning reports whether a run of the task is in flight.
func (s *Service) taskRunning(taskID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, running := s.inFlight[taskID]

	return running
}

// OneShotInFlight reports whether the item is a one-shot task whose run is in
// flight and that was not removed meanwhile. Its row is done already (the
// occurrence is consumed at dispatch), but AdminRemove still has an effect: a
// failed or interrupted run no longer brings the task back.
func (s *Service) OneShotInFlight(taskID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	info, running := s.inFlight[taskID]

	return running && info.finalOccurrence && !info.removed
}

// markRemovedWhileRunning records that a one-shot task was removed while its
// run is in flight and reports whether it did: the row is already done then, so
// the removal has nothing to write, but the settling of the run must not reopen
// the task. It is false for a task that is not running a final occurrence or
// whose removal was already recorded. The caller holds the write lock, which
// the settling also takes before it reads the mark (removedWhileRunning). A
// removal that arrives after the run has settled but before the in-flight mark
// is cleared is still reported as a removal: the task is gone either way.
func (s *Service) markRemovedWhileRunning(taskID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	info, running := s.inFlight[taskID]
	if !running || !info.finalOccurrence || info.removed {
		return false
	}
	info.removed = true
	s.inFlight[taskID] = info

	return true
}

// removedWhileRunning reads the mark markRemovedWhileRunning sets. The caller
// holds the write lock.
func (s *Service) removedWhileRunning(taskID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.inFlight[taskID].removed
}

// manualRunGates reads what a manual run needs from mu, refusing early when it
// cannot start: the scheduler is stopping, the task is already running or no
// runner is attached.
func (s *Service) manualRunGates(taskID string) (TaskRunner, HistoryGate, TaskSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.stopping {
		return nil, nil, nil, ErrServiceStopping
	}
	if _, running := s.inFlight[taskID]; running {
		return nil, nil, nil, ErrTaskBusy
	}
	if s.taskRunner == nil {
		return nil, nil, nil, ErrTaskRunnerUnavailable
	}

	return s.taskRunner, s.historyGate, s.taskSettings, nil
}

// lifecycleLocked is the context that ends when the scheduler is stopped (the
// one Run was given); a service whose Run was never called has none that ends.
// The caller holds mu.
func (s *Service) lifecycleLocked() context.Context {
	if s.lifecycle == nil {
		return context.Background()
	}

	return s.lifecycle
}

// CountActiveTasks counts the tasks of a chat that take a slot of the
// scheduled_tasks_max_per_chat cap: active and paused ones. Failed one-shots
// (kept only for a retry) and finished or removed tasks do not count.
func (s *Service) CountActiveTasks(ctx context.Context, chatID int64) (int, error) {
	if chatID == 0 {
		// A zero ChatID would mean "every chat" to the store.
		return 0, nil
	}
	items, err := s.store.ListReminders(ctx, ListFilter{ChatID: chatID, States: []State{StateActive, StatePaused}})
	if err != nil {
		return 0, err
	}

	count := 0
	for _, item := range items {
		if item.Kind.OrDefault() == KindTask {
			count++
		}
	}

	return count, nil
}

// runTask runs one claimed task, settles the result and reports it: to the
// failure notifier for every failed run and to done (when set) for a manual one. lifecycle is the scheduler's context: the runner sees it end
// when the scheduler is stopped, which is what makes a run interrupted. The
// caller has counted the goroutine in taskRuns.
func (s *Service) runTask(lifecycle context.Context, runner TaskRunner, task Reminder, occurrence time.Time, info runInfo, done chan<- RunResult) {
	defer s.taskRuns.Done()

	result := s.executeTask(lifecycle, runner, task, occurrence, info)
	if result.Failed() && !result.unretryable {
		s.notifyFailure(lifecycle, result)
	}
	if done != nil {
		done <- result
	}
}

// executeTask calls the runner and records what became of the run. The runner's
// context is cancelled with the scheduler and bounded by taskRunBackstop;
// recording is detached from both (the run has happened). The in-flight mark is
// cleared only once the outcome is recorded and the state has settled, so the
// task is never schedulable between the run and its counters.
//
// A run that ends because the scheduler is stopping is interrupted: no outcome
// and no failure are recorded. Interruption is read from the scheduler's
// context, never from the error text, so an ordinary runner timeout or cancel
// stays a failure. An interrupted one-shot is reopened so it runs after a
// restart; an interrupted recurring occurrence is lost, as the schedule has
// already moved on.
//
// Removing a task while it runs does not cancel the run: the current run
// finishes and its message may still be posted; the removal stops later ones.
// For a one-shot (done at dispatch) the removal is remembered in the in-flight
// mark, so a failed or interrupted run does not bring it back.
func (s *Service) executeTask(lifecycle context.Context, runner TaskRunner, task Reminder, occurrence time.Time, info runInfo) RunResult {
	defer s.endRun(task.ID)

	runCtx, cancel := context.WithTimeout(lifecycle, taskRunBackstop)
	outcome, err := s.callRunner(runCtx, runner, task, occurrence, info.trigger)
	cancel()

	recordCtx, cancelRecord := context.WithTimeout(context.WithoutCancel(lifecycle), taskRecordTimeout)
	defer cancelRecord()

	attrs := []any{"task_id", task.ID, "chat_id", task.Scope.ChatID, "topic_id", task.Scope.TopicID, "trigger", info.trigger}
	var fault *runFault
	// A genuine failure that returns just as shutdown starts is counted as an
	// interruption: the runner's error cannot be told from an abort, and the
	// scheduler's own context is the only evidence. The cost is one uncounted
	// failure at shutdown, which is preferred to a spurious failure (and notice)
	// for every run the shutdown cuts short.
	if err != nil && !errors.As(err, &fault) && lifecycle.Err() != nil {
		s.logger.Info("scheduled task interrupted by shutdown", attrs...)

		return s.settleInterrupted(recordCtx, task, info)
	}

	if err != nil {
		s.logger.Warn("scheduled task failed", append(attrs, "outcome", OutcomeFailed, "error", err)...)
	} else {
		s.logger.Info("scheduled task finished", append(attrs, "outcome", outcome)...)
	}

	return s.settleRun(recordCtx, task, info, outcome)
}

// callRunner invokes the runner and folds every way a run can fail into the
// returned error: an error the runner returned, an outcome that is neither
// delivered nor silent, and a panic (which must not take the process down from
// this goroutine). The last two are runFaults.
func (s *Service) callRunner(ctx context.Context, runner TaskRunner, task Reminder, occurrence time.Time, trigger RunTrigger) (outcome Outcome, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			// The stack names code, never the prompt. The panic value is
			// deliberately not recorded anywhere: it can carry prompt or
			// chat text, and it would end up in the run error and the log.
			s.logger.Error("scheduled task runner panicked",
				"task_id", task.ID, "chat_id", task.Scope.ChatID, "topic_id", task.Scope.TopicID, "stack", string(debug.Stack()))
			outcome, err = OutcomeFailed, &runFault{message: "scheduled task runner panicked"}
		}
	}()

	outcome, err = runner.RunScheduledTask(ctx, task, occurrence, trigger)
	if err != nil {
		return OutcomeFailed, err
	}
	if outcome != OutcomeDelivered && outcome != OutcomeSilent {
		return OutcomeFailed, &runFault{message: fmt.Sprintf("scheduled task runner returned outcome %q", outcome)}
	}

	return outcome, nil
}

// settleRun counts a finished run and applies what it means for the task's
// state, under the write lock (see applyRunState). Recording is best-effort:
// the run has happened, and a store failure is logged, not retried; without the
// write lock only the counters are recorded.
func (s *Service) settleRun(ctx context.Context, task Reminder, info runInfo, outcome Outcome) RunResult {
	result := RunResult{Task: task, Outcome: outcome}

	locked := s.lockWrite(ctx) == nil
	if locked {
		defer s.unlockWrite()
	} else {
		s.logger.Warn("scheduled task state not settled: write lock unavailable", "task_id", task.ID)
		if info.finalOccurrence && result.Failed() {
			// The one-shot stays done: there is nothing for a Retry to load.
			result.unretryable = true
		}
	}

	row, counted := s.countOutcome(ctx, task.ID, outcome)
	if counted {
		result.Task = row
	}
	if locked {
		s.applyRunState(ctx, &result, info, counted)
	}
	if counted {
		result.NextRun = nextRunOf(result.Task)
	}

	return result
}

// settleInterrupted handles a run cut short by shutdown: nothing is counted,
// and a one-shot (consumed at dispatch) is reopened as active so it runs after
// the restart.
func (s *Service) settleInterrupted(ctx context.Context, task Reminder, info runInfo) RunResult {
	result := RunResult{Task: task, Interrupted: true}
	if !info.finalOccurrence {
		return result
	}
	if err := s.lockWrite(ctx); err != nil {
		s.logger.Warn("interrupted one-shot task not reopened: write lock unavailable", "task_id", task.ID)

		return result
	}
	defer s.unlockWrite()

	if s.removedWhileRunning(task.ID) {
		// Removed while it ran: the removal wins, nothing to reopen.
		return result
	}

	s.reopenOneShot(ctx, &result, StateActive)

	return result
}

// applyRunState moves the task to the state its run calls for. The caller holds
// the write lock and result.Task is the stored row the outcome produced (rowRead)
// or, when recording failed, the dispatch copy.
//
//   - a one-shot dispatched by the scheduler is done already; a failure reopens
//     it as failed, so it is kept for a retry, unless it was removed while the
//     run was in flight (no reopening and no notice);
//   - a manual run of a failed one-shot completes it on success; a failure
//     leaves it failed, without a notice when it was removed meanwhile;
//   - any other failure pauses an active task once its failure streak reaches
//     the scheduled_tasks_pause_after_failures setting (0 = never), judged from
//     the stored row, never from the possibly stale in-memory copy; a task
//     whose stored row is done (removed while it ran) gets no notice;
//   - a manual run that succeeds resumes a task the scheduler paused after
//     failures (an admin's pause stays); a one-shot completes instead.
func (s *Service) applyRunState(ctx context.Context, result *RunResult, info runInfo, rowRead bool) {
	failed := result.Failed()

	switch {
	case info.finalOccurrence:
		switch {
		case !failed:
		case s.removedWhileRunning(result.Task.ID):
			// Removed while it ran: nothing to keep for a retry, and a notice
			// would promise a Retry that cannot load the task.
			result.unretryable = true
		case !s.reopenOneShot(ctx, result, StateFailed):
			result.unretryable = true
		}
	case info.fromFailed:
		switch {
		case !failed && result.Task.State == StateFailed:
			s.completeTask(ctx, result)
		case failed && rowRead && result.Task.State == StateDone:
			// Removed while the retry ran: nothing is left to retry, so no
			// notice either.
			result.unretryable = true
		}
	case failed:
		switch {
		case !rowRead:
		case result.Task.State == StateDone:
			// Removed while it ran (a recurring task, or a manual run of a
			// one-shot): nothing is left to retry, so no notice either.
			result.unretryable = true
		default:
			s.pauseAfterFailures(ctx, result)
		}
	case result.Task.State == StatePaused && result.Task.PausedByFailures:
		// Read from the stored row, not from the state at the start of the run:
		// an admin may have taken over the pause meanwhile.
		s.resumeTask(ctx, result)
	}
}

// reopenOneShot brings a one-shot task that was completed at dispatch back,
// as failed or active, and puts it back in the working set.
func (s *Service) reopenOneShot(ctx context.Context, result *RunResult, state State) bool {
	task := result.Task
	reopened, err := s.store.ReopenOneShotTask(ctx, task.ID, state)
	if err != nil {
		s.logger.Warn("failed to reopen one-shot task", "task_id", task.ID, "state", state, "error", err)

		return false
	}

	s.mu.Lock()
	delete(s.nextAttempt, task.ID)
	s.reminders[task.ID] = reopened
	s.mu.Unlock()
	s.signalWake()
	result.Task = reopened

	return true
}

// completeTask finishes a failed one-shot whose retry succeeded.
func (s *Service) completeTask(ctx context.Context, result *RunResult) {
	task := result.Task
	if err := s.store.CancelReminder(ctx, task.ID); err != nil {
		s.logger.Warn("failed to complete one-shot task after a successful retry", "task_id", task.ID, "error", err)

		return
	}

	s.mu.Lock()
	delete(s.reminders, task.ID)
	delete(s.nextAttempt, task.ID)
	s.mu.Unlock()
	s.signalWake()
	result.Task.State = StateDone
}

// pauseAfterFailures pauses an active task whose consecutive failures reached
// the configured limit. It is not an admin action and is not audited: the
// counters and the last outcome tell the story.
func (s *Service) pauseAfterFailures(ctx context.Context, result *RunResult) {
	task := result.Task
	if task.State != StateActive {
		return
	}
	limit := s.pauseLimit(ctx, task.Scope.ChatID)
	if limit <= 0 || task.ConsecutiveFailures < limit {
		return
	}

	if err := s.store.PauseTaskForFailures(ctx, task.ID, task.NextDueAt); err != nil {
		s.logger.Warn("failed to pause a task after repeated failures", "task_id", task.ID, "error", err)

		return
	}
	s.logger.Warn("scheduled task paused after repeated failures",
		"task_id", task.ID, "chat_id", task.Scope.ChatID, "topic_id", task.Scope.TopicID, "failures", task.ConsecutiveFailures)

	s.setMemoryState(task.ID, StatePaused, task.NextDueAt, true)
	result.Task.State = StatePaused
	result.Task.PausedByFailures = true
	result.AutoPaused = true
}

// resumeTask makes a task that was paused by failures active again after a
// successful manual run; like Resume, a recurring task moves to its first
// occurrence in the future, so the occurrences missed while paused do not run.
// A one-shot has no later occurrence and this run was it, so it is completed.
func (s *Service) resumeTask(ctx context.Context, result *RunResult) {
	task := result.Task
	if task.Schedule.Type == ScheduleTypeOneShot {
		s.completeTask(ctx, result)

		return
	}
	nextDue, err := resumeDue(task, s.now())
	if err != nil {
		s.logger.Warn("failed to compute the next run of a resumed task", "task_id", task.ID, "error", err)

		return
	}
	if err := s.store.SetReminderState(ctx, task.ID, StateActive, nextDue); err != nil {
		s.logger.Warn("failed to resume a task after a successful run", "task_id", task.ID, "error", err)

		return
	}

	s.setMemoryState(task.ID, StateActive, nextDue, false)
	result.Task.State = StateActive
	result.Task.PausedByFailures = false
	result.Task.NextDueAt = nextDue
}

// resumeDue is the due time a paused item gets when it is resumed at now: a
// recurring one moves to its next occurrence after now, a one-shot keeps its
// due time.
func resumeDue(item Reminder, now time.Time) (time.Time, error) {
	if item.Schedule.Type == ScheduleTypeOneShot || item.NextDueAt.After(now) {
		return item.NextDueAt, nil
	}
	_, next, _, err := computeDeliveryWindow(item, now)

	return next, err
}

// setMemoryState changes the state, due time and paused-by-failures mark of the
// in-memory copy of a task, if it is still in the working set.
func (s *Service) setMemoryState(taskID string, state State, nextDue time.Time, pausedByFailures bool) {
	s.mu.Lock()
	if current, ok := s.reminders[taskID]; ok {
		current.State = state
		current.NextDueAt = nextDue
		current.PausedByFailures = pausedByFailures
		current.UpdatedAt = s.now()
		s.reminders[taskID] = current
	}
	delete(s.nextAttempt, taskID)
	s.mu.Unlock()
	s.signalWake()
}

// pauseLimit reads the auto-pause limit from the attached settings; no settings
// or a failed lookup mean no limit (the failure is logged, and the next failed
// run looks again).
func (s *Service) pauseLimit(ctx context.Context, chatID int64) int {
	s.mu.Lock()
	settings := s.taskSettings
	s.mu.Unlock()
	if settings == nil {
		return 0
	}

	limit, err := settings.ScheduledTasksPauseAfterFailures(ctx, chatID)
	if err != nil {
		s.logger.Warn("failed to read the scheduled task pause limit", "chat_id", chatID, "error", err)

		return 0
	}

	return limit
}

// nextRunOf is the next scheduled run of a task as a notice states it: the due
// time of an active recurring task, none for anything else.
func nextRunOf(task Reminder) time.Time {
	if task.State != StateActive || task.Schedule.Type == ScheduleTypeOneShot {
		return time.Time{}
	}

	return task.NextDueAt
}

// notifyFailure hands a failed scheduled run to the notifier on a context
// detached from shutdown and bounded by the delivery timeout. A notifier that
// panics is logged and contained: this runs in the run goroutine.
func (s *Service) notifyFailure(lifecycle context.Context, result RunResult) {
	s.mu.Lock()
	notifier := s.failureNotifier
	s.mu.Unlock()
	if notifier == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(lifecycle), s.deliveryTimeout)
	defer cancel()
	defer func() {
		if recovered := recover(); recovered != nil {
			s.logger.Error("scheduled task failure notifier panicked", "task_id", result.Task.ID, "stack", string(debug.Stack()))
		}
	}()

	notifier.NotifyTaskFailure(ctx, result)
}

// countOutcome records one handled occurrence in the store and brings the
// in-memory copy (counters, last outcome and run time, failure streak) in step
// with the row the store returns, which it hands back. Only those fields are
// merged: the schedule and state of the copy may have been changed meanwhile and
// stay as they are. A store failure is logged and ignored (false is returned):
// the counters are statistics and never block the schedule.
func (s *Service) countOutcome(ctx context.Context, itemID string, outcome Outcome) (Reminder, bool) {
	row, err := s.store.RecordReminderOutcome(ctx, itemID, outcome, s.now())
	if err != nil {
		if !errors.Is(err, ErrReminderNotFound) {
			s.logger.Warn("failed to record scheduled item outcome", "item_id", itemID, "outcome", outcome, "error", err)
		}

		return Reminder{}, false
	}

	s.mu.Lock()
	if current, ok := s.reminders[itemID]; ok {
		current.Counters = row.Counters
		current.ConsecutiveFailures = row.ConsecutiveFailures
		current.LastRunAt = row.LastRunAt
		current.LastOutcome = row.LastOutcome
		current.LastOutcomeAt = row.LastOutcomeAt
		s.reminders[itemID] = current
	}
	s.mu.Unlock()

	return row, true
}

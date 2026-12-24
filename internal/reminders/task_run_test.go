package reminders

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
)

// failureNotifierStub records the results the scheduler reports.
type failureNotifierStub struct {
	mu      sync.Mutex
	results []RunResult
}

func (n *failureNotifierStub) NotifyTaskFailure(_ context.Context, result RunResult) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.results = append(n.results, result)
}

func (n *failureNotifierStub) all() []RunResult {
	n.mu.Lock()
	defer n.mu.Unlock()

	return append([]RunResult(nil), n.results...)
}

func oneShotTask(id string, due time.Time) Reminder {
	task := scheduledTask(id, due)
	task.Schedule = Schedule{Type: ScheduleTypeOneShot}

	return task
}

// failing makes every run of the harness' runner fail.
func (h *taskHarness) failing() {
	h.runner.mu.Lock()
	h.runner.outcome, h.runner.err = "", errors.New("llm down")
	h.runner.mu.Unlock()
}

func (h *taskHarness) succeeding() {
	h.runner.mu.Lock()
	h.runner.outcome, h.runner.err = OutcomeDelivered, nil
	h.runner.mu.Unlock()
}

// scheduledRun dispatches whatever is due and waits for the run to settle.
func (h *taskHarness) scheduledRun(t *testing.T) {
	t.Helper()

	h.svc.processDue(context.Background())
	waitStarted(t, h.runner)
	h.svc.taskRuns.Wait()
}

func TestAutoPauseBoundary(t *testing.T) {
	cases := []struct {
		name       string
		limit      int
		failures   int
		wantState  State
		wantPaused bool
	}{
		{"one below the limit stays active", 3, 2, StateActive, false},
		{"the limit pauses", 3, 3, StatePaused, true},
		{"limit of one pauses at the first failure", 1, 1, StatePaused, true},
		{"zero never pauses", 0, 6, StateActive, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newTaskHarness(t, &senderStub{})
			h.svc.AttachTaskGates(nil, &settingsStub{enabled: true, pauseAfter: tc.limit})
			notifier := &failureNotifierStub{}
			h.svc.AttachFailureNotifier(notifier)
			h.failing()
			seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))

			for i := 0; i < tc.failures; i++ {
				h.clock.advance(24 * time.Hour)
				h.scheduledRun(t)
			}

			got := h.stored("task_a")
			if got.State != tc.wantState || got.ConsecutiveFailures != tc.failures || got.Counters.Failed != tc.failures {
				t.Fatalf("after %d failures: stored = %+v, want state %s", tc.failures, got, tc.wantState)
			}
			results := notifier.all()
			if len(results) != tc.failures {
				t.Fatalf("%d notices, want one per failure (%d)", len(results), tc.failures)
			}
			last := results[len(results)-1]
			if last.AutoPaused != tc.wantPaused || (last.Task.State == StatePaused) != tc.wantPaused {
				t.Fatalf("last result = %+v, want auto-paused %v", last, tc.wantPaused)
			}
			if got.PausedByFailures != tc.wantPaused {
				t.Fatalf("paused-by-failures mark = %v, want %v", got.PausedByFailures, tc.wantPaused)
			}
			if tc.wantPaused {
				if !last.NextRun.IsZero() {
					t.Fatalf("a paused task reports a next run: %s", last.NextRun)
				}
				if mem, ok := h.memory("task_a"); !ok || mem.State != StatePaused {
					t.Fatalf("in-memory copy = %+v, want paused", mem)
				}
				if wait := h.svc.nextWait(); wait >= 0 {
					t.Fatalf("nextWait() = %s with only a paused task, want no wake", wait)
				}
			} else if !last.NextRun.Equal(got.NextDueAt) || last.NextRun.IsZero() {
				t.Fatalf("next run = %s, want the stored %s", last.NextRun, got.NextDueAt)
			}
		})
	}
}

// The streak that decides the pause is the stored row's, not the possibly
// stale in-memory copy's.
func TestAutoPauseReadsTheStoredStreak(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.svc.AttachTaskGates(nil, &settingsStub{enabled: true, pauseAfter: 3})
	h.failing()
	task := scheduledTask("task_a", stateNow.Add(-time.Hour))
	task.ConsecutiveFailures = 2
	seed(h.svc, h.store, task)
	h.svc.mu.Lock()
	stale := h.svc.reminders["task_a"]
	stale.ConsecutiveFailures = 0
	h.svc.reminders["task_a"] = stale
	h.svc.mu.Unlock()

	h.scheduledRun(t)

	if got := h.stored("task_a"); got.State != StatePaused || got.ConsecutiveFailures != 3 {
		t.Fatalf("stored = %+v, want paused at the stored streak of 3", got)
	}
}

func TestAutoPauseNeedsAReadableLimit(t *testing.T) {
	h, logs := newTaskHarness(t, &senderStub{})
	h.svc.AttachTaskGates(nil, &settingsStub{enabled: true, pauseErr: errors.New("db down")})
	h.failing()
	task := scheduledTask("task_a", stateNow.Add(-time.Hour))
	task.ConsecutiveFailures = 9
	seed(h.svc, h.store, task)

	h.scheduledRun(t)

	if got := h.stored("task_a"); got.State != StateActive {
		t.Fatalf("state = %s, want active: an unreadable limit must not pause", got.State)
	}
	if !strings.Contains(logs.String(), "pause limit") {
		t.Fatalf("the failed lookup is not logged:\n%s", logs.String())
	}

	// No settings attached at all: no limit either.
	h2, _ := newTaskHarness(t, &senderStub{})
	h2.failing()
	task2 := scheduledTask("task_b", stateNow.Add(-time.Hour))
	task2.ConsecutiveFailures = 9
	seed(h2.svc, h2.store, task2)
	h2.scheduledRun(t)
	if got := h2.stored("task_b"); got.State != StateActive {
		t.Fatalf("state = %s without settings, want active", got.State)
	}
}

func TestFailedOneShotLifecycle(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	notifier := &failureNotifierStub{}
	h.svc.AttachFailureNotifier(notifier)
	h.failing()
	due := stateNow.Add(-time.Hour)
	seed(h.svc, h.store, oneShotTask("task_once", due))

	// The run fails: the task is kept as failed, not done.
	h.scheduledRun(t)
	got := h.stored("task_once")
	if got.State != StateFailed || got.Counters.Failed != 1 || !got.NextDueAt.Equal(due) {
		t.Fatalf("after the failed run: %+v, want failed with the due time kept", got)
	}
	if mem, ok := h.memory("task_once"); !ok || mem.State != StateFailed {
		t.Fatalf("a failed one-shot must stay in the working set: %+v %v", mem, ok)
	}
	results := notifier.all()
	if len(results) != 1 || results[0].Task.State != StateFailed || !results[0].NextRun.IsZero() || results[0].AutoPaused || results[0].Task.Title != "Digest" {
		t.Fatalf("failure notice data = %+v", results)
	}
	// The scheduler never picks a failed task up by itself.
	if wait := h.svc.nextWait(); wait >= 0 {
		t.Fatalf("nextWait() = %s with only a failed task, want no wake", wait)
	}

	// A failed retry keeps it failed; the caller composes the new notice from the result.
	result, err := h.svc.RunNow(context.Background(), "task_once", 99)
	if err != nil {
		t.Fatalf("RunNow() = %v", err)
	}
	if !result.Failed() || result.Task.State != StateFailed || !result.NextRun.IsZero() || result.Task.Counters.Failed != 2 {
		t.Fatalf("failed retry = %+v", result)
	}
	if got := h.stored("task_once"); got.State != StateFailed {
		t.Fatalf("state = %s after a failed retry, want failed", got.State)
	}
	if len(notifier.all()) != 2 {
		t.Fatalf("%d notices after the scheduled and the failed manual run, want one each", len(notifier.all()))
	}

	// A successful retry completes it.
	h.succeeding()
	result, err = h.svc.RunNow(context.Background(), "task_once", 99)
	if err != nil || result.Outcome != OutcomeDelivered || result.Task.State != StateDone {
		t.Fatalf("successful retry = %+v, %v", result, err)
	}
	if got := h.stored("task_once"); got.State != StateDone || got.Counters.Delivered != 1 || got.ConsecutiveFailures != 0 {
		t.Fatalf("stored after the retry = %+v, want done", got)
	}
	if _, ok := h.memory("task_once"); ok {
		t.Fatal("a completed one-shot stays in the working set")
	}
	if _, err := h.svc.RunNow(context.Background(), "task_once", 99); !errors.Is(err, ErrReminderNotFound) {
		t.Fatalf("RunNow() on a completed task = %v, want ErrReminderNotFound", err)
	}
}

func TestSuccessfulOneShotStaysDone(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	notifier := &failureNotifierStub{}
	h.svc.AttachFailureNotifier(notifier)
	seed(h.svc, h.store, oneShotTask("task_once", stateNow.Add(-time.Hour)))

	h.scheduledRun(t)

	if got := h.stored("task_once"); got.State != StateDone || h.store.reopenCalls != 0 {
		t.Fatalf("stored = %+v, reopened %d times, want done and never reopened", got, h.store.reopenCalls)
	}
	if len(notifier.all()) != 0 {
		t.Fatal("a successful run raised a failure notice")
	}
}

func TestRetryResumesATaskPausedByFailures(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	task := scheduledTask("task_a", stateNow.Add(-72*time.Hour)) // missed occurrences while paused
	task.State = StatePaused
	task.PausedByFailures = true
	task.ConsecutiveFailures = 3
	seed(h.svc, h.store, task)

	// A failed retry keeps it paused and does not claim a new auto-pause.
	h.failing()
	result, err := h.svc.RunNow(context.Background(), "task_a", 99)
	if err != nil {
		t.Fatalf("RunNow() = %v", err)
	}
	if !result.Failed() || result.AutoPaused || result.Task.State != StatePaused || !result.NextRun.IsZero() {
		t.Fatalf("failed retry = %+v", result)
	}
	if got := h.stored("task_a"); got.State != StatePaused || !got.PausedByFailures || got.ConsecutiveFailures != 4 {
		t.Fatalf("stored = %+v, want paused with a longer streak", got)
	}

	// A successful retry resumes it at the first future occurrence.
	h.succeeding()
	result, err = h.svc.RunNow(context.Background(), "task_a", 99)
	if err != nil {
		t.Fatalf("RunNow() = %v", err)
	}
	got := h.stored("task_a")
	if got.State != StateActive || got.PausedByFailures || !got.NextDueAt.After(stateNow) || got.ConsecutiveFailures != 0 {
		t.Fatalf("stored = %+v, want active, in the future, streak reset", got)
	}
	if result.Task.State != StateActive || !result.NextRun.Equal(got.NextDueAt) {
		t.Fatalf("result = %+v, want the resumed state and next run", result)
	}
	if mem, _ := h.memory("task_a"); mem.State != StateActive || mem.PausedByFailures || !mem.NextDueAt.Equal(got.NextDueAt) {
		t.Fatalf("in-memory copy = %+v, want resumed", mem)
	}
	if wait := h.svc.nextWait(); wait <= 0 {
		t.Fatalf("nextWait() = %s after the resume, want a wait for the next occurrence", wait)
	}
}

func TestManualRunDoesNotResumeATaskPausedByAnAdmin(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	task := scheduledTask("task_a", stateNow.Add(time.Hour))
	task.State = StatePaused // no failure streak: paused on purpose
	seed(h.svc, h.store, task)

	result, err := h.svc.RunNow(context.Background(), "task_a", 99)
	if err != nil || result.Outcome != OutcomeDelivered {
		t.Fatalf("RunNow() = %+v, %v", result, err)
	}
	if got := h.stored("task_a"); got.State != StatePaused {
		t.Fatalf("state = %s, want a deliberate pause to survive a manual run", got.State)
	}
}

func TestRunNowLeavesTheScheduleAlone(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	due := stateNow.Add(6 * time.Hour)
	seed(h.svc, h.store, scheduledTask("task_a", due))

	result, err := h.svc.RunNow(context.Background(), "task_a", 99)
	if err != nil {
		t.Fatalf("RunNow() = %v", err)
	}

	call := h.runner.calls[0]
	if call.trigger != RunTriggerManual || !call.occurrence.Equal(stateNow) || call.task.Prompt != taskTestPrompt || call.task.Scope.TopicID != 9 {
		t.Fatalf("runner call = %+v", call)
	}
	got := h.stored("task_a")
	if !got.NextDueAt.Equal(due) || got.State != StateActive || got.Counters.Delivered != 1 || !got.LastRunAt.Equal(stateNow) {
		t.Fatalf("stored = %+v, want the due time kept and the run counted", got)
	}
	if !result.NextRun.Equal(due) || result.Outcome != OutcomeDelivered || result.Interrupted {
		t.Fatalf("result = %+v", result)
	}
	if h.svc.RunningTasks() != 0 {
		t.Fatal("the task is still marked in flight")
	}
}

func TestRunNowIsRefusedWhileTheTaskRuns(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	gate := make(chan struct{})
	h.runner.gate = gate
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))

	// A scheduled run is in flight.
	h.svc.processDue(context.Background())
	waitStarted(t, h.runner)
	if _, err := h.svc.RunNow(context.Background(), "task_a", 99); !errors.Is(err, ErrTaskBusy) {
		t.Fatalf("RunNow() during a scheduled run = %v, want ErrTaskBusy", err)
	}
	close(gate)
	h.svc.taskRuns.Wait()

	// A manual run is in flight: another one and the scheduler both keep out.
	gate = make(chan struct{})
	h.runner.mu.Lock()
	h.runner.gate = gate
	h.runner.mu.Unlock()
	first := make(chan error, 1)
	go func() {
		_, err := h.svc.RunNow(context.Background(), "task_a", 99)
		first <- err
	}()
	waitStarted(t, h.runner)
	if _, err := h.svc.RunNow(context.Background(), "task_a", 99); !errors.Is(err, ErrTaskBusy) {
		t.Fatalf("second RunNow() = %v, want ErrTaskBusy", err)
	}
	h.clock.advance(48 * time.Hour) // the task is overdue again
	h.svc.processDue(context.Background())
	if h.runner.callCount() != 2 {
		t.Fatalf("%d runs while a manual run was in flight, want no scheduled overlap", h.runner.callCount())
	}
	close(gate)
	if err := <-first; err != nil {
		t.Fatalf("first RunNow() = %v", err)
	}
	if got := h.svc.RunningTasks(); got != 0 {
		t.Fatalf("RunningTasks() = %d after both finished", got)
	}
}

// Two Retry presses of one notice: once the first run has failed, the second
// press's stamp is no longer the task's, so it claims nothing.
func TestRetryFailedRefusesTheStampOfAReplacedFailure(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	spy := &auditSpy{}
	h.svc.SetAuditRecorder(spy)
	h.failing()
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))
	h.scheduledRun(t)
	stamp := h.stored("task_a").FailureStamp()
	ran := h.runner.callCount()

	result, err := h.svc.RetryFailed(context.Background(), "task_a", updateAdminID, stamp)
	if err != nil || !result.Failed() {
		t.Fatalf("first RetryFailed() = %+v, %v", result, err)
	}
	if _, err := h.svc.RetryFailed(context.Background(), "task_a", updateAdminID, stamp); !errors.Is(err, ErrRetryStale) {
		t.Fatalf("second RetryFailed() = %v, want ErrRetryStale", err)
	}

	if got := h.runner.callCount() - ran; got != 1 {
		t.Fatalf("the runner ran %d times for two presses, want 1", got)
	}
	if len(spy.events) != 1 || spy.events[0].Action != audit.ActionScheduleRun {
		t.Fatalf("events = %+v, want one schedule.run", spy.events)
	}
}

// A task whose last run did not fail has nothing to retry, whatever the stamp.
func TestRetryFailedRefusesATaskThatDidNotFail(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(time.Hour)))

	if _, err := h.svc.RetryFailed(context.Background(), "task_a", 99, h.stored("task_a").FailureStamp()); !errors.Is(err, ErrRetryStale) {
		t.Fatalf("RetryFailed() = %v, want ErrRetryStale", err)
	}
	if h.runner.callCount() != 0 {
		t.Fatal("a refused retry ran")
	}
}

// settlingStore lets a test act right after the claim has read a task's row.
type settlingStore struct {
	Store
	afterGet func()
}

func (s settlingStore) GetReminder(ctx context.Context, id string) (Reminder, bool, error) {
	item, ok, err := s.Store.GetReminder(ctx, id)
	s.afterGet()

	return item, ok, err
}

// A run that could not take the write lock settles while a claim holds it. The
// claim looks for a run before it reads the row, so it never pairs a row read
// before the outcome was stored with a task that is idle by now.
func TestClaimDoesNotPairAStaleRowWithAnIdleTask(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.failing()
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))
	h.scheduledRun(t)
	stamp := h.stored("task_a").FailureStamp()
	ran := h.runner.callCount()

	h.svc.mu.Lock()
	h.svc.inFlight["task_a"] = runInfo{}
	h.svc.mu.Unlock()
	// afterGet clears the mark; clear it even if the claim never reads the task.
	t.Cleanup(func() { h.svc.endRun("task_a") })
	h.svc.store = settlingStore{Store: h.store, afterGet: func() {
		if _, err := h.store.RecordReminderOutcome(context.Background(), "task_a", OutcomeFailed, stateNow); err != nil {
			t.Errorf("RecordReminderOutcome() = %v", err)
		}
		h.svc.endRun("task_a")
	}}

	if _, err := h.svc.RetryFailed(context.Background(), "task_a", 99, stamp); !errors.Is(err, ErrTaskBusy) {
		t.Errorf("RetryFailed() = %v, want ErrTaskBusy", err)
	}
	h.svc.taskRuns.Wait()
	if got := h.runner.callCount() - ran; got != 0 {
		t.Fatalf("the runner ran %d times on a replaced failure", got)
	}
}

// A refused claim leaves the button good: the same stamp runs later. A busy
// task answers busy before the stamp is looked at.
func TestRetryFailedAfterARefusalStillRuns(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.failing()
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))
	h.scheduledRun(t)
	stamp := h.stored("task_a").FailureStamp()
	h.succeeding()
	ran := h.runner.callCount()

	gate := &gateStub{}
	gate.paused.Store(true)
	h.svc.AttachTaskGates(gate, nil)
	if _, err := h.svc.RetryFailed(context.Background(), "task_a", 99, stamp); !errors.Is(err, ErrHistoryPaused) {
		t.Fatalf("RetryFailed() = %v, want ErrHistoryPaused", err)
	}
	gate.paused.Store(false)

	release := make(chan struct{})
	h.runner.gate = release
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := h.svc.RetryFailed(ctx, "task_a", 99, stamp); !errors.Is(err, ErrRunInProgress) {
		t.Fatalf("RetryFailed() = %v, want the run accepted and still going", err)
	}
	if _, err := h.svc.RetryFailed(context.Background(), "task_a", 99, "0.0"); !errors.Is(err, ErrTaskBusy) {
		t.Fatalf("RetryFailed() while running = %v, want ErrTaskBusy", err)
	}
	close(release)
	h.svc.taskRuns.Wait()
	if got := h.runner.callCount() - ran; got != 1 {
		t.Fatalf("the runner ran %d times, want 1", got)
	}
}

func TestRunNowRefusals(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) *taskHarness {
		h, _ := newTaskHarness(t, &senderStub{})
		seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(time.Hour)))

		return h
	}
	cases := []struct {
		name string
		prep func(h *taskHarness)
		id   string
		want error
	}{
		{"unknown id", func(*taskHarness) {}, "nope", ErrReminderNotFound},
		{"a reminder", func(h *taskHarness) {
			seed(h.svc, h.store, oneShot("rem_a", stateNow.Add(time.Hour), StateActive))
		}, "rem_a", ErrNotATask},
		{"a removed task", func(h *taskHarness) {
			if _, err := h.svc.AdminRemove(ctx, "task_a", 99); err != nil {
				t.Fatal(err)
			}
		}, "task_a", ErrReminderNotFound},
		{"no runner", func(h *taskHarness) { h.svc.AttachTaskRunner(nil) }, "task_a", ErrTaskRunnerUnavailable},
		{"history paused", func(h *taskHarness) {
			gate := &gateStub{}
			gate.paused.Store(true)
			h.svc.AttachTaskGates(gate, nil)
		}, "task_a", ErrHistoryPaused},
		{"tasks disabled", func(h *taskHarness) { h.svc.AttachTaskGates(nil, &settingsStub{enabled: false}) }, "task_a", ErrTasksDisabled},
		{"access denied", func(h *taskHarness) {
			h.svc.canDeliver = func(context.Context, int64) (bool, error) { return false, nil }
		}, "task_a", ErrTaskNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := setup(t)
			tc.prep(h)

			if _, err := h.svc.RunNow(ctx, tc.id, 99); !errors.Is(err, tc.want) {
				t.Fatalf("RunNow() = %v, want %v", err, tc.want)
			}
			if h.runner.callCount() != 0 || h.svc.RunningTasks() != 0 {
				t.Fatal("a refused run started")
			}
			if tc.id == "task_a" && h.stored("task_a").Counters != (Counters{}) {
				t.Fatalf("a refusal was counted: %+v", h.stored("task_a").Counters)
			}
		})
	}

	t.Run("access lookup failure", func(t *testing.T) {
		h := setup(t)
		h.svc.canDeliver = func(context.Context, int64) (bool, error) { return false, errors.New("store down") }
		if _, err := h.svc.RunNow(ctx, "task_a", 99); err == nil || h.runner.callCount() != 0 {
			t.Fatalf("RunNow() = %v, want a refusal", err)
		}
	})
}

func TestRunNowIsRefusedOnceTheSchedulerStops(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(time.Hour)))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.svc.Run(ctx) }()
	// Run is up once it has loaded: a manual run works while it runs.
	if _, err := h.svc.RunNow(context.Background(), "task_a", 99); err != nil {
		t.Fatalf("RunNow() while running = %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() = %v", err)
	}

	if _, err := h.svc.RunNow(context.Background(), "task_a", 99); !errors.Is(err, ErrServiceStopping) {
		t.Fatalf("RunNow() after Run returned = %v, want ErrServiceStopping", err)
	}
}

// When the caller stops waiting the run carries on and records itself.
func TestRunNowCallerGivingUpDoesNotCancelTheRun(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	gate := make(chan struct{})
	h.runner.gate = gate
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(time.Hour)))

	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, 1)
	go func() {
		_, err := h.svc.RunNow(ctx, "task_a", 99)
		got <- err
	}()
	waitStarted(t, h.runner)
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) {
		t.Fatalf("RunNow() = %v, want the context error", err)
	}

	close(gate)
	h.svc.taskRuns.Wait()
	if stored := h.stored("task_a"); stored.Counters.Delivered != 1 {
		t.Fatalf("the abandoned run was not recorded: %+v", stored)
	}
}

func TestActiveTaskCapCounting(t *testing.T) {
	store := newStoreStub()
	svc := newStateService(store, &senderStub{})
	task := func(id string, st State) Reminder {
		item := scheduledTask(id, stateNow.Add(time.Hour))
		item.State = st

		return item
	}
	store.items["t_active"] = task("t_active", StateActive)
	store.items["t_paused"] = task("t_paused", StatePaused)
	store.items["t_failed"] = task("t_failed", StateFailed)
	store.items["t_done"] = task("t_done", StateDone)
	other := task("t_other_chat", StateActive)
	other.Scope.ChatID = -200
	store.items["t_other_chat"] = other
	store.items["rem_a"] = oneShot("rem_a", stateNow.Add(time.Hour), StateActive) // chat -100, but a reminder

	got, err := svc.CountActiveTasks(context.Background(), -100)
	if err != nil || got != 2 {
		t.Fatalf("CountActiveTasks() = %d, %v; want 2 (active and paused tasks only)", got, err)
	}
	if got, _ := svc.CountActiveTasks(context.Background(), 0); got != 0 {
		t.Fatalf("CountActiveTasks(0) = %d, want 0", got)
	}
}

// Shutdown interrupts a run: it records nothing and counts no failure.
func TestShutdownInterruptsRunsWithoutRecordingAFailure(t *testing.T) {
	cases := []struct {
		name  string
		task  func() Reminder
		check func(t *testing.T, got Reminder)
	}{
		{"recurring occurrence is lost", func() Reminder { return scheduledTask("task_a", stateNow.Add(-time.Hour)) }, func(t *testing.T, got Reminder) {
			if got.State != StateActive || !got.NextDueAt.After(stateNow) {
				t.Fatalf("stored = %+v, want the occurrence advanced and not rolled back", got)
			}
		}},
		{"one-shot is reopened to run after the restart", func() Reminder { return oneShotTask("task_a", stateNow.Add(-time.Hour)) }, func(t *testing.T, got Reminder) {
			if got.State != StateActive || !got.NextDueAt.Equal(stateNow.Add(-time.Hour)) {
				t.Fatalf("stored = %+v, want active with the due time kept", got)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newTaskHarness(t, &senderStub{})
			notifier := &failureNotifierStub{}
			h.svc.AttachFailureNotifier(notifier)
			// The runner aborts when its context ends, with an error of its own
			// that says nothing about shutdown.
			h.runner.fn = func(ctx context.Context) (Outcome, error) {
				<-ctx.Done()

				return "", errors.New("llm request aborted")
			}
			h.store.items["task_a"] = tc.task()

			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- h.svc.Run(ctx) }()
			waitStarted(t, h.runner)
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Run() = %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("Run() did not return after the interrupted run ended")
			}

			got := h.stored("task_a")
			if got.Counters != (Counters{}) || got.ConsecutiveFailures != 0 || got.LastOutcome != "" || !got.LastRunAt.IsZero() {
				t.Fatalf("an interrupted run was recorded: %+v", got)
			}
			tc.check(t, got)
			if len(notifier.all()) != 0 {
				t.Fatal("an interrupted run raised a failure notice")
			}
		})
	}
}

// Interruption is read from the scheduler's context, not from the error: a
// runner that times out on its own is an ordinary failure.
func TestRunnerTimeoutIsAFailureNotAnInterruption(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.runner.fn = func(context.Context) (Outcome, error) { return "", context.DeadlineExceeded }
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))

	h.scheduledRun(t)

	if got := h.stored("task_a"); got.Counters.Failed != 1 || got.ConsecutiveFailures != 1 {
		t.Fatalf("stored = %+v, want a counted failure", got)
	}
}

func TestRunStopsWaitingForRunsAfterTheDrainTimeout(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.svc.SetTaskDrainTimeout(50 * time.Millisecond)
	gate := make(chan struct{})
	h.runner.gate = gate // the runner ignores its context
	h.store.items["task_a"] = scheduledTask("task_a", stateNow.Add(-time.Hour))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.svc.Run(ctx) }()
	waitStarted(t, h.runner)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run() did not give up on a run that ignores shutdown")
	}
	if h.svc.RunningTasks() != 1 {
		t.Fatal("the run was expected to still be going")
	}

	close(gate)
	h.svc.taskRuns.Wait()
	if got := h.stored("task_a"); got.Counters.Delivered != 1 {
		t.Fatalf("the late run was not recorded: %+v", got)
	}
}

func TestDisabledOneShotIsKeptPendingAndCountedOnce(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	settings := &settingsStub{enabled: false}
	h.svc.AttachTaskGates(nil, settings)
	due := stateNow.Add(-time.Hour)
	seed(h.svc, h.store, oneShotTask("task_once", due))

	h.svc.processDue(context.Background())

	got := h.stored("task_once")
	if got.State != StateActive || !got.NextDueAt.Equal(due) || got.Counters.SkippedDisabled != 1 || got.LastOutcome != OutcomeSkippedDisabled {
		t.Fatalf("stored = %+v, want the one-shot kept pending and counted", got)
	}
	if h.runner.callCount() != 0 || h.svc.RunningTasks() != 0 {
		t.Fatal("a one-shot ran in a chat where tasks are disabled")
	}
	if wait := h.svc.nextWait(); wait != taskDisabledBackoff {
		t.Fatalf("nextWait() = %s, want the %s backoff", wait, taskDisabledBackoff)
	}

	// Looked at again after the backoff: still pending, not counted again.
	for i := 0; i < 3; i++ {
		h.clock.advance(taskDisabledBackoff)
		h.svc.processDue(context.Background())
	}
	if got := h.stored("task_once"); got.State != StateActive || got.Counters.SkippedDisabled != 1 {
		t.Fatalf("stored = %+v after repeated checks, want one skipped_disabled", got)
	}

	// Enabled again: it runs and completes.
	settings.enabled = true
	h.clock.advance(taskDisabledBackoff)
	h.scheduledRun(t)
	if got := h.stored("task_once"); got.State != StateDone || got.Counters.Delivered != 1 {
		t.Fatalf("stored = %+v, want the pending one-shot run once enabled", got)
	}
}

func TestDisabledRecurringTaskStillAdvances(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.svc.AttachTaskGates(nil, &settingsStub{enabled: false})
	due := stateNow.Add(-time.Hour)
	seed(h.svc, h.store, scheduledTask("task_a", due))

	h.svc.processDue(context.Background())

	if got := h.stored("task_a"); got.Counters.SkippedDisabled != 1 || !got.NextDueAt.Equal(due.Add(24*time.Hour)) {
		t.Fatalf("stored = %+v, want the occurrence skipped and counted", got)
	}
}

func TestAccessDenialStillConsumesAOneShot(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.svc.canDeliver = func(context.Context, int64) (bool, error) { return false, nil }
	seed(h.svc, h.store, oneShotTask("task_once", stateNow.Add(-time.Hour)))

	h.svc.processDue(context.Background())

	if got := h.stored("task_once"); got.State != StateDone || got.Counters.SkippedAccess != 1 {
		t.Fatalf("stored = %+v, want the one-shot consumed by the denial", got)
	}
}

func TestDeferralIsExplainedOnceInAWhile(t *testing.T) {
	h, logs := newTaskHarness(t, &senderStub{})
	h.svc.AttachTaskRunner(nil)
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))
	lines := func() int { return strings.Count(logs.String(), "scheduled task dispatch deferred") }

	h.svc.processDue(context.Background())
	if lines() != 1 || !strings.Contains(logs.String(), "no task runner attached") {
		t.Fatalf("first deferral not explained once:\n%s", logs.String())
	}
	h.clock.advance(taskDeferInterval)
	h.svc.processDue(context.Background())
	h.clock.advance(taskDeferInterval)
	h.svc.processDue(context.Background())
	if lines() != 1 {
		t.Fatalf("%d lines within the rate limit, want 1", lines())
	}
	h.clock.advance(taskDeferLogInterval)
	h.svc.processDue(context.Background())
	if lines() != 2 {
		t.Fatalf("%d lines after the interval, want 2", lines())
	}

	// A paused history is explained too, with its own reason.
	gate := &gateStub{}
	gate.paused.Store(true)
	h.svc.AttachTaskRunner(h.runner)
	h.svc.AttachTaskGates(gate, nil)
	h.clock.advance(taskDeferLogInterval)
	h.svc.processDue(context.Background())
	if !strings.Contains(logs.String(), "history paused") {
		t.Fatalf("a paused history is not explained:\n%s", logs.String())
	}
}

func TestFailedRunsLogAtWarnAndPanicsLogTheStack(t *testing.T) {
	h, logs := newTaskHarness(t, &senderStub{})
	h.failing()
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))
	h.scheduledRun(t)

	out := logs.String()
	if !strings.Contains(out, `level=WARN msg="scheduled task failed"`) || strings.Contains(out, "level=ERROR") {
		t.Fatalf("an ordinary failed run must log at Warn only:\n%s", out)
	}

	h2, logs2 := newTaskHarness(t, &senderStub{})
	h2.runner.panics = true
	seed(h2.svc, h2.store, scheduledTask("task_b", stateNow.Add(-time.Hour)))
	h2.scheduledRun(t)

	out = logs2.String()
	if !strings.Contains(out, "scheduled task runner panicked") || !strings.Contains(out, "stack=") || !strings.Contains(out, "runtime/debug.Stack") {
		t.Fatalf("a recovered panic must log its stack:\n%s", out)
	}
	if strings.Contains(out, "SECRET-PROMPT") || strings.Contains(logs.String(), "SECRET-PROMPT") {
		t.Fatal("the prompt reached the logs")
	}
	if got := h2.stored("task_b"); got.Counters.Failed != 1 {
		t.Fatalf("a panic is a failure: %+v", got)
	}
}

func TestFailureNotifierOnlyHearsOfScheduledFailures(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	notifier := &failureNotifierStub{}
	h.svc.AttachFailureNotifier(notifier)
	seed(h.svc, h.store, scheduledTask("task_ok", stateNow.Add(-time.Hour)))
	h.scheduledRun(t)
	if len(notifier.all()) != 0 {
		t.Fatal("a successful run raised a failure notice")
	}

	hf, _ := newTaskHarness(t, &senderStub{})
	notifier = &failureNotifierStub{}
	hf.svc.AttachFailureNotifier(notifier)
	hf.failing()
	seed(hf.svc, hf.store, scheduledTask("task_bad", stateNow.Add(-time.Hour)))
	hf.scheduledRun(t)

	results := notifier.all()
	if len(results) != 1 {
		t.Fatalf("%d notices, want one", len(results))
	}
	if result := results[0]; !result.Failed() || result.Interrupted || result.Task.Title != "Digest" || result.NextRun.IsZero() {
		t.Fatalf("notice data = %+v", result)
	}
}

// The probed sequences: a pause the admin chose is never undone by a run.
func TestAdminPauseSurvivesSuccessfulManualRuns(t *testing.T) {
	ctx := context.Background()

	t.Run("fail once, admin pauses, retry succeeds", func(t *testing.T) {
		h, _ := newTaskHarness(t, &senderStub{})
		h.svc.AttachTaskGates(nil, &settingsStub{enabled: true, pauseAfter: 3})
		h.failing()
		seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))
		h.scheduledRun(t) // one failure: still active

		if res, err := h.svc.Pause(ctx, "task_a", 99); err != nil || !res.Changed {
			t.Fatalf("Pause() = %+v, %v", res, err)
		}
		h.succeeding()
		if _, err := h.svc.RunNow(ctx, "task_a", 7); err != nil {
			t.Fatalf("RunNow() = %v", err)
		}
		if got := h.stored("task_a"); got.State != StatePaused || got.ConsecutiveFailures != 0 {
			t.Fatalf("stored = %+v, want the admin's pause kept", got)
		}
	})

	t.Run("clean admin pause, run-now fails then succeeds", func(t *testing.T) {
		h, _ := newTaskHarness(t, &senderStub{})
		h.svc.AttachTaskGates(nil, &settingsStub{enabled: true, pauseAfter: 3})
		task := scheduledTask("task_a", stateNow.Add(time.Hour))
		task.State = StatePaused
		seed(h.svc, h.store, task)

		h.failing()
		res, err := h.svc.RunNow(ctx, "task_a", 99)
		if err != nil || !res.Failed() || res.AutoPaused {
			t.Fatalf("failing RunNow() = %+v, %v", res, err)
		}
		h.succeeding()
		if _, err := h.svc.RunNow(ctx, "task_a", 99); err != nil {
			t.Fatalf("RunNow() = %v", err)
		}
		if got := h.stored("task_a"); got.State != StatePaused || got.PausedByFailures {
			t.Fatalf("stored = %+v, want it still paused by the admin", got)
		}
	})

	t.Run("an admin taking over an auto-pause keeps it", func(t *testing.T) {
		h, _ := newTaskHarness(t, &senderStub{})
		h.svc.AttachTaskGates(nil, &settingsStub{enabled: true, pauseAfter: 1})
		h.failing()
		seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))
		h.scheduledRun(t)
		if got := h.stored("task_a"); got.State != StatePaused || !got.PausedByFailures {
			t.Fatalf("stored = %+v, want an auto-pause", got)
		}

		res, err := h.svc.Pause(ctx, "task_a", 99)
		if err != nil || !res.Changed || res.Reminder.PausedByFailures {
			t.Fatalf("Pause() on an auto-paused task = %+v, %v; want the mark cleared", res, err)
		}
		if again, _ := h.svc.Pause(ctx, "task_a", 99); again.Changed {
			t.Fatal("pausing an admin-paused task changed something")
		}
		h.succeeding()
		if _, err := h.svc.RunNow(ctx, "task_a", 7); err != nil {
			t.Fatalf("RunNow() = %v", err)
		}
		if got := h.stored("task_a"); got.State != StatePaused || got.PausedByFailures {
			t.Fatalf("stored = %+v, want the admin's pause kept", got)
		}
	})

	t.Run("an admin resume clears the mark", func(t *testing.T) {
		h, _ := newTaskHarness(t, &senderStub{})
		h.svc.AttachTaskGates(nil, &settingsStub{enabled: true, pauseAfter: 1})
		h.failing()
		seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))
		h.scheduledRun(t)

		if res, err := h.svc.Resume(ctx, "task_a", 99, stateNow); err != nil || !res.Changed {
			t.Fatalf("Resume() = %+v, %v", res, err)
		}
		if got := h.stored("task_a"); got.State != StateActive || got.PausedByFailures {
			t.Fatalf("stored = %+v, want active without the mark", got)
		}
		if mem, _ := h.memory("task_a"); mem.PausedByFailures {
			t.Fatal("the in-memory copy kept the mark")
		}
	})
}

func TestRetryAfterAutoPauseResumesAndClearsTheMark(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.svc.AttachTaskGates(nil, &settingsStub{enabled: true, pauseAfter: 2})
	h.failing()
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))
	h.scheduledRun(t)
	h.clock.advance(24 * time.Hour)
	h.scheduledRun(t)
	if got := h.stored("task_a"); got.State != StatePaused || !got.PausedByFailures {
		t.Fatalf("stored = %+v, want auto-paused", got)
	}

	// Days pass while it is paused, then the retry succeeds.
	h.clock.advance(5 * 24 * time.Hour)
	h.succeeding()
	res, err := h.svc.RunNow(context.Background(), "task_a", 7)
	if err != nil {
		t.Fatalf("RunNow() = %v", err)
	}
	got := h.stored("task_a")
	if got.State != StateActive || got.PausedByFailures || got.ConsecutiveFailures != 0 || !got.NextDueAt.After(h.clock.now()) {
		t.Fatalf("stored = %+v, want active, marker cleared, next occurrence in the future", got)
	}
	if res.Task.State != StateActive || res.Task.PausedByFailures || !res.NextRun.Equal(got.NextDueAt) {
		t.Fatalf("result = %+v", res)
	}
}

func TestAutoPausedOneShotCompletesOnASuccessfulRetry(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.svc.AttachTaskGates(nil, &settingsStub{enabled: true, pauseAfter: 1})
	seed(h.svc, h.store, oneShotTask("task_once", stateNow.Add(time.Hour))) // pending, run early by hand

	h.failing()
	res, err := h.svc.RunNow(context.Background(), "task_once", 99)
	if err != nil || !res.AutoPaused {
		t.Fatalf("failing RunNow() = %+v, %v; want an auto-pause", res, err)
	}
	h.clock.advance(2 * time.Hour) // its due time passes while paused
	h.succeeding()
	res, err = h.svc.RunNow(context.Background(), "task_once", 99)
	if err != nil || res.Task.State != StateDone {
		t.Fatalf("successful retry = %+v, %v; want done", res, err)
	}
	if got := h.stored("task_once"); got.State != StateDone {
		t.Fatalf("stored = %+v, want done, not resumed with a past due time", got)
	}
	if _, ok := h.memory("task_once"); ok {
		t.Fatal("a completed one-shot stays in the working set")
	}
}

// Every failed run is reported once, whoever started it and whether or not the
// caller still waits.
func TestEveryFailedRunIsReportedOnce(t *testing.T) {
	t.Run("a waited manual failure", func(t *testing.T) {
		h, _ := newTaskHarness(t, &senderStub{})
		notifier := &failureNotifierStub{}
		h.svc.AttachFailureNotifier(notifier)
		h.failing()
		seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(time.Hour)))

		res, err := h.svc.RunNow(context.Background(), "task_a", 99)
		if err != nil || !res.Failed() {
			t.Fatalf("RunNow() = %+v, %v", res, err)
		}
		results := notifier.all()
		if len(results) != 1 || results[0].Task.ID != "task_a" || results[0].Task.Counters.Failed != 1 {
			t.Fatalf("notices = %+v, want exactly one", results)
		}
	})

	t.Run("an abandoned manual failure that pauses the task", func(t *testing.T) {
		h, _ := newTaskHarness(t, &senderStub{})
		notifier := &failureNotifierStub{}
		h.svc.AttachFailureNotifier(notifier)
		h.svc.AttachTaskGates(nil, &settingsStub{enabled: true, pauseAfter: 1})
		gate := make(chan struct{})
		h.runner.gate = gate
		h.failing()
		seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(time.Hour)))

		ctx, cancel := context.WithCancel(context.Background())
		got := make(chan error, 1)
		go func() {
			_, err := h.svc.RunNow(ctx, "task_a", 99)
			got <- err
		}()
		waitStarted(t, h.runner)
		cancel()
		if err := <-got; !errors.Is(err, context.Canceled) {
			t.Fatalf("RunNow() = %v, want the context error", err)
		}
		close(gate)
		h.svc.taskRuns.Wait()

		results := notifier.all()
		if len(results) != 1 || !results[0].AutoPaused || results[0].Task.State != StatePaused {
			t.Fatalf("notices = %+v, want one with the auto-pause", results)
		}
	})
}

func TestNoticeOmitsTheNextRunWhenTheOutcomeCouldNotBeRecorded(t *testing.T) {
	h, logs := newTaskHarness(t, &senderStub{})
	notifier := &failureNotifierStub{}
	h.svc.AttachFailureNotifier(notifier)
	h.failing()
	h.store.recordErr = errors.New("disk full")
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))

	h.scheduledRun(t)

	results := notifier.all()
	if len(results) != 1 || !results[0].NextRun.IsZero() {
		t.Fatalf("notices = %+v, want one without a (stale) next run", results)
	}
	if !strings.Contains(logs.String(), "failed to record scheduled item outcome") {
		t.Fatalf("the recording failure is not logged:\n%s", logs.String())
	}
}

func TestFailedOneShotThatCannotBeKeptIsNotAnnounced(t *testing.T) {
	h, logs := newTaskHarness(t, &senderStub{})
	notifier := &failureNotifierStub{}
	h.svc.AttachFailureNotifier(notifier)
	h.failing()
	h.store.reopenErr = errors.New("disk full")
	seed(h.svc, h.store, oneShotTask("task_once", stateNow.Add(-time.Hour)))

	h.scheduledRun(t)

	if len(notifier.all()) != 0 {
		t.Fatalf("a notice promised a Retry for a task that cannot be loaded: %+v", notifier.all())
	}
	if !strings.Contains(logs.String(), "failed to reopen one-shot task") {
		t.Fatalf("the reopen failure is not logged:\n%s", logs.String())
	}
}

func TestRecurringTaskRemovedDuringAFailedRunIsNotAnnounced(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	notifier := &failureNotifierStub{}
	h.svc.AttachFailureNotifier(notifier)
	gate := make(chan struct{})
	h.runner.gate = gate
	h.failing()
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))

	h.svc.processDue(context.Background())
	waitStarted(t, h.runner)
	if res, err := h.svc.AdminRemove(context.Background(), "task_a", 99); err != nil || !res.Changed {
		t.Fatalf("AdminRemove() during the run = %+v, %v", res, err)
	}
	close(gate)
	h.svc.taskRuns.Wait()

	if len(notifier.all()) != 0 {
		t.Fatalf("a notice promised a Retry for a removed task: %+v", notifier.all())
	}
	if got := h.store.items["task_a"]; got.State != StateDone || got.Counters.Failed != 1 {
		t.Fatalf("stored task = %+v, want it done with the failure counted", got)
	}
}

// A retry of a failed one-shot that is removed while the retry runs: the failure
// must not post a notice whose Retry has nothing to load.
func TestFailedOneShotRemovedDuringARetryIsNotAnnounced(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	notifier := &failureNotifierStub{}
	h.svc.AttachFailureNotifier(notifier)
	h.failing()
	task := oneShotTask("task_once", stateNow.Add(-time.Hour))
	task.State = StateFailed
	seed(h.svc, h.store, task)
	gate := make(chan struct{})
	h.runner.gate = gate

	ran := make(chan error, 1)
	go func() {
		_, err := h.svc.RunNow(context.Background(), "task_once", 99)
		ran <- err
	}()
	waitStarted(t, h.runner)
	if res, err := h.svc.AdminRemove(context.Background(), "task_once", 99); err != nil || !res.Changed {
		t.Fatalf("AdminRemove() during the retry = %+v, %v", res, err)
	}
	close(gate)
	if err := <-ran; err != nil {
		t.Fatalf("RunNow() = %v", err)
	}
	h.svc.taskRuns.Wait()

	if len(notifier.all()) != 0 {
		t.Fatalf("a notice promised a Retry for a removed task: %+v", notifier.all())
	}
	if got := h.stored("task_once"); got.State != StateDone || got.Counters.Failed != 1 {
		t.Fatalf("stored task = %+v, want it done with the failure counted", got)
	}
}

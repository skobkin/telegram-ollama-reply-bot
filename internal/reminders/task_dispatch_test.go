package reminders

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

const taskTestPrompt = "Summarize the news. SECRET-PROMPT"

// fakeClock is a settable clock safe to read from the run goroutines.
type fakeClock struct{ nanos atomic.Int64 }

func newFakeClock(at time.Time) *fakeClock {
	c := &fakeClock{}
	c.set(at)

	return c
}

func (c *fakeClock) set(at time.Time) { c.nanos.Store(at.UnixNano()) }
func (c *fakeClock) now() time.Time   { return time.Unix(0, c.nanos.Load()).UTC() }
func (c *fakeClock) advance(d time.Duration) {
	c.nanos.Add(int64(d))
}

type runCall struct {
	task       Reminder
	occurrence time.Time
	trigger    RunTrigger
}

// taskRunnerStub records its calls and, when gate is set, blocks every run
// until the gate is closed.
type taskRunnerStub struct {
	mu      sync.Mutex
	calls   []runCall
	started chan runCall
	gate    chan struct{}
	outcome Outcome
	err     error
	panics  bool
	// fn, when set, replaces the canned answer and sees the run's context.
	fn func(ctx context.Context) (Outcome, error)
}

func newTaskRunnerStub() *taskRunnerStub {
	return &taskRunnerStub{started: make(chan runCall, 16), outcome: OutcomeDelivered}
}

func (r *taskRunnerStub) RunScheduledTask(ctx context.Context, task Reminder, occurrence time.Time, trigger RunTrigger) (Outcome, error) {
	call := runCall{task: task, occurrence: occurrence, trigger: trigger}
	r.mu.Lock()
	r.calls = append(r.calls, call)
	gate, outcome, err, panics, fn := r.gate, r.outcome, r.err, r.panics, r.fn
	r.mu.Unlock()
	r.started <- call

	if gate != nil {
		<-gate
	}
	if fn != nil {
		return fn(ctx)
	}
	if panics {
		panic("runner exploded")
	}

	return outcome, err
}

func (r *taskRunnerStub) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.calls)
}

type gateStub struct{ paused atomic.Bool }

func (g *gateStub) Paused() bool { return g.paused.Load() }

type settingsStub struct {
	enabled bool
	err     error
	// pauseAfter and pauseErr answer the auto-pause limit lookup.
	pauseAfter int
	pauseErr   error
}

func (s *settingsStub) ScheduledTasksEnabled(context.Context, int64) (bool, error) {
	return s.enabled, s.err
}

func (s *settingsStub) ScheduledTasksPauseAfterFailures(context.Context, int64) (int, error) {
	return s.pauseAfter, s.pauseErr
}

func scheduledTask(id string, due time.Time) Reminder {
	return Reminder{
		ID: id, Kind: KindTask, Scope: state.ConversationScope{ChatID: -100, TopicID: 9}, CreatorUserID: 7,
		Text: "Digest", Title: "Digest", Prompt: taskTestPrompt,
		Schedule: Schedule{Type: ScheduleTypeIntervalDays, IntervalValue: 1}, NextDueAt: due, State: StateActive,
		CreatedAt: stateNow.Add(-72 * time.Hour), UpdatedAt: stateNow.Add(-72 * time.Hour),
	}
}

type taskHarness struct {
	svc    *Service
	store  *storeStub
	runner *taskRunnerStub
	clock  *fakeClock
}

type syncBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuilder) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.b.Write(p)
}

func (s *syncBuilder) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.b.String()
}

func newTaskHarness(t *testing.T, sender Sender) (*taskHarness, *syncBuilder) {
	t.Helper()

	store := newStoreStub()
	logs := &syncBuilder{}
	svc := NewService(store, sender, []int64{updateAdminID}, nil, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	clock := newFakeClock(stateNow)
	svc.now = clock.now
	runner := newTaskRunnerStub()
	svc.AttachTaskRunner(runner)

	return &taskHarness{svc: svc, store: store, runner: runner, clock: clock}, logs
}

// waitStarted returns the next run the runner began, failing after a generous
// deadline (a hang, not a timing assertion).
func waitStarted(t *testing.T, r *taskRunnerStub) runCall {
	t.Helper()

	select {
	case call := <-r.started:
		return call
	case <-time.After(10 * time.Second):
		t.Fatal("the runner was not called")

		return runCall{}
	}
}

// stored reads the store stub, which is not safe for concurrent use: call it
// only while no run is writing (before the first dispatch, while the runner is
// blocked, or after taskRuns.Wait).
func (h *taskHarness) stored(id string) Reminder {
	return h.store.items[id]
}

func (h *taskHarness) memory(id string) (Reminder, bool) {
	h.svc.mu.Lock()
	defer h.svc.mu.Unlock()
	item, ok := h.svc.reminders[id]

	return item, ok
}

func TestDueTaskRunsAsynchronouslyAndTheOutcomeIsRecorded(t *testing.T) {
	h, logs := newTaskHarness(t, &senderStub{})
	gate := make(chan struct{})
	h.runner.gate = gate
	due := stateNow.Add(-time.Hour)
	seed(h.svc, h.store, scheduledTask("task_a", due))

	h.svc.processDue(context.Background())
	call := waitStarted(t, h.runner)

	if call.trigger != RunTriggerSchedule || !call.occurrence.Equal(due) || call.task.Prompt != taskTestPrompt || call.task.Scope.TopicID != 9 {
		t.Fatalf("runner call = %+v", call)
	}
	if got := h.svc.RunningTasks(); got != 1 {
		t.Fatalf("RunningTasks() = %d while the run is blocked, want 1", got)
	}
	// The occurrence advanced at dispatch, before the run finished.
	wantNext := due.Add(24 * time.Hour)
	if got := h.stored("task_a"); !got.NextDueAt.Equal(wantNext) || got.State != StateActive || got.Counters.Delivered != 0 {
		t.Fatalf("stored while running = %+v, want next due %s and nothing counted yet", got, wantNext)
	}

	close(gate)
	h.svc.taskRuns.Wait()

	got := h.stored("task_a")
	if got.Counters.Delivered != 1 || got.LastOutcome != OutcomeDelivered || !got.LastRunAt.Equal(stateNow) || got.ConsecutiveFailures != 0 {
		t.Fatalf("stored after the run = %+v", got)
	}
	if !got.LastDeliveredAt.IsZero() {
		t.Fatalf("a task run must not set last_delivered_at: %v", got.LastDeliveredAt)
	}
	if mem, ok := h.memory("task_a"); !ok || mem.Counters.Delivered != 1 || mem.LastOutcome != OutcomeDelivered || !mem.LastRunAt.Equal(stateNow) || !mem.NextDueAt.Equal(wantNext) {
		t.Fatalf("in-memory copy not in step: %+v (found %t)", mem, ok)
	}
	if got := h.svc.RunningTasks(); got != 0 {
		t.Fatalf("RunningTasks() = %d after the run, want 0", got)
	}
	if strings.Contains(logs.String(), "SECRET-PROMPT") {
		t.Fatalf("the prompt was logged:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "task_id=task_a") || !strings.Contains(logs.String(), "topic_id=9") {
		t.Fatalf("the run log lacks its ids:\n%s", logs.String())
	}
}

// A task that is still running must not hold up a reminder due at the same time.
func TestSlowTaskDoesNotDelayAReminder(t *testing.T) {
	sender := &lockedSender{}
	h, _ := newTaskHarness(t, sender)
	gate := make(chan struct{})
	h.runner.gate = gate
	// The task sorts first (earlier due time) and never finishes within the test.
	seed(h.svc, h.store, scheduledTask("task_slow", stateNow.Add(-2*time.Hour)))
	seed(h.svc, h.store, oneShot("rem_a", stateNow.Add(-time.Hour), StateActive))

	h.svc.processDue(context.Background())
	waitStarted(t, h.runner)

	if sender.count() != 1 {
		t.Fatalf("the reminder was not delivered while the task was running: %d sends", sender.count())
	}
	if got := h.svc.RunningTasks(); got != 1 {
		t.Fatalf("RunningTasks() = %d, want the task still running", got)
	}
	close(gate)
	h.svc.taskRuns.Wait()
}

func TestRemindersAreStillDeliveredAndCounted(t *testing.T) {
	sender := &lockedSender{}
	h, _ := newTaskHarness(t, sender)
	seed(h.svc, h.store, everyTwoDays("rem_a", stateNow.Add(-time.Hour), StateActive))

	h.svc.processDue(context.Background())

	if h.runner.callCount() != 0 {
		t.Fatal("a reminder went to the task runner")
	}
	got := h.stored("rem_a")
	if sender.count() != 1 || got.Counters.Delivered != 1 || got.LastOutcome != OutcomeDelivered {
		t.Fatalf("reminder = %+v after %d sends", got, sender.count())
	}
	if mem, _ := h.memory("rem_a"); mem.Counters.Delivered != 1 {
		t.Fatalf("in-memory copy not counted: %+v", mem)
	}
}

func TestOnlyTheLatestMissedOccurrenceRuns(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	// Daily task last due 3.5 days ago: occurrences at -3.5d, -2.5d, -1.5d, -0.5d.
	due := stateNow.Add(-84 * time.Hour)
	seed(h.svc, h.store, scheduledTask("task_a", due))

	h.svc.processDue(context.Background())
	call := waitStarted(t, h.runner)
	h.svc.taskRuns.Wait()

	wantOccurrence := due.Add(72 * time.Hour)
	if !call.occurrence.Equal(wantOccurrence) {
		t.Fatalf("occurrence = %s, want the latest missed %s", call.occurrence, wantOccurrence)
	}
	if got := h.stored("task_a"); !got.NextDueAt.Equal(wantOccurrence.Add(24*time.Hour)) || !got.NextDueAt.After(stateNow) {
		t.Fatalf("next due = %s, want the first future occurrence", got.NextDueAt)
	}
	if h.runner.callCount() != 1 {
		t.Fatalf("%d runs, want exactly one for the whole backlog", h.runner.callCount())
	}
}

func TestOneShotTaskIsCompletedAtDispatch(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	task := scheduledTask("task_once", stateNow.Add(-30*24*time.Hour)) // however late
	task.Schedule = Schedule{Type: ScheduleTypeOneShot}
	seed(h.svc, h.store, task)

	h.svc.processDue(context.Background())
	call := waitStarted(t, h.runner)
	h.svc.taskRuns.Wait()

	if !call.occurrence.Equal(task.NextDueAt) {
		t.Fatalf("occurrence = %s, want %s", call.occurrence, task.NextDueAt)
	}
	if got := h.stored("task_once"); got.State != StateDone || got.Counters.Delivered != 1 {
		t.Fatalf("stored = %+v, want done and counted", got)
	}
	if _, ok := h.memory("task_once"); ok {
		t.Fatal("a completed one-shot task stays in the working set")
	}
}

func TestRunningTaskIsNotSchedulableAndNeverOverlaps(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	gate := make(chan struct{})
	h.runner.gate = gate
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))

	h.svc.processDue(context.Background())
	waitStarted(t, h.runner)

	// Make the running task overdue again, as a long run or a manual change might.
	h.svc.mu.Lock()
	running := h.svc.reminders["task_a"]
	running.NextDueAt = stateNow.Add(-time.Minute)
	h.svc.reminders["task_a"] = running
	h.svc.mu.Unlock()

	if wait := h.svc.nextWait(); wait >= 0 {
		t.Fatalf("nextWait() = %s with only an overdue running task, want no wake (-1)", wait)
	}
	h.svc.processDue(context.Background())
	if err := h.svc.deliverDue(context.Background(), "task_a"); err != nil {
		t.Fatalf("deliverDue() = %v", err)
	}
	if h.runner.callCount() != 1 {
		t.Fatalf("%d runs of one task at once, want 1", h.runner.callCount())
	}

	close(gate)
	h.svc.taskRuns.Wait()

	// Once finished it is schedulable again, and the overdue occurrence runs.
	if wait := h.svc.nextWait(); wait != 0 {
		t.Fatalf("nextWait() = %s after the run, want 0 for the overdue task", wait)
	}
	h.svc.processDue(context.Background())
	waitStarted(t, h.runner)
	h.svc.taskRuns.Wait()
	if h.runner.callCount() != 2 {
		t.Fatalf("%d runs, want a second one after the first finished", h.runner.callCount())
	}
}

func TestPausedHistoryDefersTasksWithoutAdvancingOrCounting(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	gate := &gateStub{}
	gate.paused.Store(true)
	h.svc.AttachTaskGates(gate, nil)
	due := stateNow.Add(-time.Hour)
	seed(h.svc, h.store, scheduledTask("task_a", due))

	h.svc.processDue(context.Background())

	if h.runner.callCount() != 0 {
		t.Fatal("a task ran while history was paused")
	}
	got := h.stored("task_a")
	if !got.NextDueAt.Equal(due) || got.Counters != (Counters{}) || got.LastOutcome != "" {
		t.Fatalf("a deferred task was advanced or counted: %+v", got)
	}
	// No spin: the next look is a bounded interval away, not immediate.
	if wait := h.svc.nextWait(); wait != taskDeferInterval {
		t.Fatalf("nextWait() = %s, want the defer interval %s", wait, taskDeferInterval)
	}

	// Still paused after the interval: deferred again.
	h.clock.advance(taskDeferInterval)
	h.svc.processDue(context.Background())
	if h.runner.callCount() != 0 {
		t.Fatal("a task ran while history was still paused")
	}

	// History resumes: the next look runs the pending occurrence.
	gate.paused.Store(false)
	h.clock.advance(taskDeferInterval)
	h.svc.processDue(context.Background())
	call := waitStarted(t, h.runner)
	h.svc.taskRuns.Wait()
	if !call.occurrence.Equal(due) {
		t.Fatalf("occurrence = %s, want the deferred %s", call.occurrence, due)
	}
}

func TestTaskWaitsForARunnerInsteadOfFailing(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.svc.AttachTaskRunner(nil)
	due := stateNow.Add(-time.Hour)
	seed(h.svc, h.store, scheduledTask("task_a", due))

	h.svc.processDue(context.Background())
	if got := h.stored("task_a"); !got.NextDueAt.Equal(due) || got.Counters != (Counters{}) {
		t.Fatalf("a task without a runner was advanced or counted: %+v", got)
	}
	if wait := h.svc.nextWait(); wait != taskDeferInterval {
		t.Fatalf("nextWait() = %s, want %s and no spin", wait, taskDeferInterval)
	}

	h.svc.AttachTaskRunner(h.runner)
	h.clock.advance(taskDeferInterval)
	h.svc.processDue(context.Background())
	waitStarted(t, h.runner)
	h.svc.taskRuns.Wait()
}

func TestAccessDenialSkipsTheOccurrenceAndCountsIt(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.svc.canDeliver = func(context.Context, int64) (bool, error) { return false, nil }
	due := stateNow.Add(-time.Hour)
	seed(h.svc, h.store, scheduledTask("task_a", due))

	h.svc.processDue(context.Background())

	if h.runner.callCount() != 0 {
		t.Fatal("a denied chat's task ran")
	}
	got := h.stored("task_a")
	if got.Counters.SkippedAccess != 1 || got.LastOutcome != OutcomeSkippedAccess || !got.NextDueAt.Equal(due.Add(24*time.Hour)) || got.State != StateActive {
		t.Fatalf("stored = %+v, want skipped_access counted and the occurrence advanced", got)
	}
	if !got.LastRunAt.IsZero() {
		t.Fatalf("a skip set last_run_at: %v", got.LastRunAt)
	}
	if h.svc.RunningTasks() != 0 {
		t.Fatal("a skipped occurrence left the task in flight")
	}
}

func TestAccessCheckFailureKeepsTheOccurrencePending(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.svc.canDeliver = func(context.Context, int64) (bool, error) { return false, errors.New("store down") }
	due := stateNow.Add(-time.Hour)
	seed(h.svc, h.store, scheduledTask("task_a", due))

	h.svc.processDue(context.Background())

	got := h.stored("task_a")
	if h.runner.callCount() != 0 || !got.NextDueAt.Equal(due) || got.Counters != (Counters{}) {
		t.Fatalf("a failed access check ran, advanced or counted the task: %+v", got)
	}
	if wait := h.svc.nextWait(); wait != accessRetryBackoff {
		t.Fatalf("nextWait() = %s, want the access backoff %s", wait, accessRetryBackoff)
	}
}

func TestDisabledTasksSkipTheOccurrenceButKeepTheTask(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.svc.AttachTaskGates(nil, &settingsStub{enabled: false})
	due := stateNow.Add(-time.Hour)
	seed(h.svc, h.store, scheduledTask("task_a", due))

	h.svc.processDue(context.Background())

	if h.runner.callCount() != 0 {
		t.Fatal("a task ran in a chat where tasks are disabled")
	}
	got := h.stored("task_a")
	if got.Counters.SkippedDisabled != 1 || got.LastOutcome != OutcomeSkippedDisabled || got.State != StateActive || !got.NextDueAt.Equal(due.Add(24*time.Hour)) {
		t.Fatalf("stored = %+v, want skipped_disabled counted, the task kept and advanced", got)
	}

	// Enabling it again lets the next occurrence run.
	h.svc.AttachTaskGates(nil, &settingsStub{enabled: true})
	h.clock.set(due.Add(25 * time.Hour))
	h.svc.processDue(context.Background())
	waitStarted(t, h.runner)
	h.svc.taskRuns.Wait()
}

func TestAccessDenialIsCheckedBeforeTheSwitch(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.svc.canDeliver = func(context.Context, int64) (bool, error) { return false, nil }
	h.svc.AttachTaskGates(nil, &settingsStub{enabled: false})
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))

	h.svc.processDue(context.Background())

	if got := h.stored("task_a").Counters; got.SkippedAccess != 1 || got.SkippedDisabled != 0 {
		t.Fatalf("counters = %+v, want only skipped_access", got)
	}
}

func TestSettingsLookupFailureKeepsTheOccurrencePending(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.svc.AttachTaskGates(nil, &settingsStub{err: errors.New("db down")})
	due := stateNow.Add(-time.Hour)
	seed(h.svc, h.store, scheduledTask("task_a", due))

	h.svc.processDue(context.Background())

	if got := h.stored("task_a"); h.runner.callCount() != 0 || !got.NextDueAt.Equal(due) || got.Counters != (Counters{}) {
		t.Fatalf("a failed settings lookup ran, advanced or counted the task: %+v", got)
	}
	if wait := h.svc.nextWait(); wait != accessRetryBackoff {
		t.Fatalf("nextWait() = %s, want the backoff %s", wait, accessRetryBackoff)
	}
}

func TestRunOutcomesAreCounted(t *testing.T) {
	cases := []struct {
		name    string
		outcome Outcome
		err     error
		panics  bool
		check   func(Reminder) bool
	}{
		{"silent", OutcomeSilent, nil, false, func(r Reminder) bool { return r.Counters.Silent == 1 && r.ConsecutiveFailures == 0 }},
		{"error", "", errors.New("llm down"), false, func(r Reminder) bool {
			return r.Counters.Failed == 1 && r.ConsecutiveFailures == 1 && r.LastOutcome == OutcomeFailed
		}},
		{"unsupported outcome", OutcomeSkippedAccess, nil, false, func(r Reminder) bool { return r.Counters.Failed == 1 && r.Counters.SkippedAccess == 0 }},
		{"panic", "", nil, true, func(r Reminder) bool { return r.Counters.Failed == 1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newTaskHarness(t, &senderStub{})
			h.runner.outcome, h.runner.err, h.runner.panics = tc.outcome, tc.err, tc.panics
			seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))

			h.svc.processDue(context.Background())
			waitStarted(t, h.runner)
			h.svc.taskRuns.Wait()

			got := h.stored("task_a")
			if !tc.check(got) || !got.LastRunAt.Equal(stateNow) {
				t.Fatalf("stored = %+v", got)
			}
			if h.svc.RunningTasks() != 0 {
				t.Fatal("the task is still marked in flight")
			}
		})
	}
}

func TestSuccessResetsTheFailureStreak(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	task := scheduledTask("task_a", stateNow.Add(-time.Hour))
	task.ConsecutiveFailures = 2
	seed(h.svc, h.store, task)

	h.svc.processDue(context.Background())
	waitStarted(t, h.runner)
	h.svc.taskRuns.Wait()

	if got := h.stored("task_a"); got.ConsecutiveFailures != 0 {
		t.Fatalf("consecutive failures = %d after a success", got.ConsecutiveFailures)
	}
	if mem, _ := h.memory("task_a"); mem.ConsecutiveFailures != 0 {
		t.Fatalf("in-memory copy keeps the streak: %d", mem.ConsecutiveFailures)
	}
}

// An edit that lands while the task runs keeps its schedule; the outcome only
// updates the counters of the in-memory copy.
func TestOutcomeDoesNotOverwriteAnEditMadeDuringTheRun(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	gate := make(chan struct{})
	h.runner.gate = gate
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))

	h.svc.processDue(context.Background())
	waitStarted(t, h.runner)

	updated, err := h.svc.UpdateReminder(context.Background(), state.ConversationScope{ChatID: -100}, 7, "task_a", UpdateRequest{
		ScheduleType: "interval_days", RunAt: stateNow.Add(48 * time.Hour).Format(time.RFC3339), IntervalValue: 3,
	})
	if err != nil {
		t.Fatalf("UpdateReminder() during a run = %v", err)
	}
	close(gate)
	h.svc.taskRuns.Wait()

	mem, ok := h.memory("task_a")
	if !ok || !mem.NextDueAt.Equal(updated.NextDueAt) || mem.Schedule.IntervalValue != 3 {
		t.Fatalf("the edit was overwritten by the outcome: %+v", mem)
	}
	if mem.Counters.Delivered != 1 {
		t.Fatalf("the in-memory copy missed the outcome: %+v", mem)
	}
}

func TestRunWaitsForTheRunsInFlightOnShutdown(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	gate := make(chan struct{})
	h.runner.gate = gate
	h.store.items["task_a"] = scheduledTask("task_a", stateNow.Add(-time.Hour))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.svc.Run(ctx) }()
	waitStarted(t, h.runner)

	cancel()
	select {
	case err := <-done:
		t.Fatalf("Run() returned (%v) while a task was still running", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(gate)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run() did not return after the run finished")
	}
	// The run finished and was recorded even though the scheduler was cancelled.
	if got := h.stored("task_a"); got.Counters.Delivered != 1 {
		t.Fatalf("the run's outcome was lost at shutdown: %+v", got)
	}
}

// With an overdue recurring task in flight, Run must park instead of spinning:
// a spinning loop reads the clock thousands of times in the window. (A one-shot
// would leave the working set at dispatch and prove nothing.)
func TestRunDoesNotSpinOnAnInFlightOverdueTask(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	gate := make(chan struct{})
	h.runner.gate = gate
	var reads atomic.Int64
	h.svc.now = func() time.Time {
		reads.Add(1)

		return stateNow
	}
	h.store.items["task_a"] = scheduledTask("task_a", stateNow.Add(-time.Hour))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.svc.Run(ctx) }()
	waitStarted(t, h.runner)

	// The occurrence advanced at dispatch; make the in-memory copy overdue again
	// while the run is still going, and let the loop look at it.
	h.svc.mu.Lock()
	running := h.svc.reminders["task_a"]
	running.NextDueAt = stateNow.Add(-time.Minute)
	h.svc.reminders["task_a"] = running
	h.svc.mu.Unlock()
	h.svc.signalWake()

	time.Sleep(100 * time.Millisecond)
	if n := reads.Load(); n > 1000 {
		t.Fatalf("the scheduler read the clock %d times with a task in flight: it is spinning", n)
	}
	cancel()
	close(gate)
	if err := <-done; err != nil {
		t.Fatalf("Run() = %v", err)
	}
}

func TestUpdateRefusesTextChangesOnTasks(t *testing.T) {
	store := newStoreStub()
	svc := newStateService(store, &senderStub{})
	seed(svc, store, scheduledTask("task_a", stateNow.Add(time.Hour)))

	text := "new words"
	_, err := svc.UpdateReminder(context.Background(), state.ConversationScope{ChatID: -100}, 7, "task_a", UpdateRequest{Text: &text})
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("UpdateReminder(text) on a task = %v, want a ValidationError", err)
	}
	if got := store.items["task_a"]; got.Text != "Digest" || got.Title != "Digest" || got.Prompt != taskTestPrompt {
		t.Fatalf("the refused update changed the task: %+v", got)
	}

	// The schedule can still change.
	if _, err := svc.UpdateReminder(context.Background(), state.ConversationScope{ChatID: -100}, 7, "task_a", UpdateRequest{
		ScheduleType: "interval_days", RunAt: stateNow.Add(2 * time.Hour).Format(time.RFC3339), IntervalValue: 2,
	}); err != nil {
		t.Fatalf("schedule update on a task = %v", err)
	}
}

func TestSameDeliveryStateSeesTitleAndPromptEdits(t *testing.T) {
	base := scheduledTask("task_a", stateNow)
	if !SameDeliveryState(base, base) {
		t.Fatal("identical copies differ")
	}
	edited := base
	edited.Prompt = "something else"
	if SameDeliveryState(base, edited) {
		t.Fatal("a prompt edit is not detected")
	}
	edited = base
	edited.Title = "renamed"
	if SameDeliveryState(base, edited) {
		t.Fatal("a title edit is not detected")
	}
}

func TestReminderDeniedByAccessPolicyIsCounted(t *testing.T) {
	svc, store, _ := dueAccessTestService(t, func(context.Context, int64) (bool, error) { return false, nil })
	reminder := accessTestReminder("rem_a", -100123, Schedule{Type: ScheduleTypeIntervalDays, IntervalValue: 1}, time.Date(2026, 11, 10, 11, 0, 0, 0, time.UTC))
	store.items[reminder.ID] = reminder

	if err := svc.deliverReminder(context.Background(), reminder); err != nil {
		t.Fatalf("deliverReminder() = %v", err)
	}
	if got := store.items["rem_a"]; got.Counters.SkippedAccess != 1 || got.LastOutcome != OutcomeSkippedAccess {
		t.Fatalf("stored = %+v, want skipped_access counted", got)
	}
}

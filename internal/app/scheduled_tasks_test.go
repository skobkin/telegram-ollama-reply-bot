package app

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/telegram/bot"
)

type fixedAvailability struct{ status state.Availability }

func (f *fixedAvailability) Status() state.AvailabilityStatus {
	return state.AvailabilityStatus{State: f.status}
}
func (f *fixedAvailability) Changed() <-chan struct{} { return nil }

func TestHistoryPausedFollowsTheUpdateGateSource(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		source state.AvailabilitySource
		want   bool
	}{
		{"available", &fixedAvailability{state.Available}, false},
		{"unavailable", &fixedAvailability{state.Unavailable}, true},
		{"incompatible", &fixedAvailability{state.Incompatible}, true},
		{"memory backend without a source", nil, false},
	} {
		if got := (historyPaused{source: tc.source}).Paused(); got != tc.want {
			t.Errorf("%s: Paused = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The scheduler asks the current runtime settings at every use: the chat's
// switch (global default and per-chat override) and the auto-pause limit.
func TestTaskSettingsReadTheCurrentRuntimeSettings(t *testing.T) {
	t.Parallel()

	const chatID = int64(-1001)
	enabledOverride := false
	runtime := adminconfig.DefaultRuntimeSettings()
	runtime.ScheduledTasksPauseAfterFailures = 4
	store := &settingsStubStore{
		global: adminconfig.GlobalSettings{ScheduledTasksEnabled: true, Runtime: &runtime},
		chat:   adminconfig.ChatSettings{ChatID: chatID, ScheduledTasksEnabled: &enabledOverride},
		found:  true,
	}
	settings := taskSettings{admin: adminconfig.NewService(store, nil, nil)}

	if enabled, err := settings.ScheduledTasksEnabled(context.Background(), chatID); err != nil || enabled {
		t.Fatalf("the chat override must win: enabled = %v, err = %v", enabled, err)
	}
	store.found = false
	if enabled, err := settings.ScheduledTasksEnabled(context.Background(), chatID); err != nil || !enabled {
		t.Fatalf("without an override the global default applies: enabled = %v, err = %v", enabled, err)
	}
	if limit, err := settings.ScheduledTasksPauseAfterFailures(context.Background(), chatID); err != nil || limit != 4 {
		t.Fatalf("limit = %d, err = %v", limit, err)
	}
}

// taskStore holds one overdue active task and nothing else.
type taskStore struct {
	task reminders.Reminder
}

func (s *taskStore) CreateReminder(context.Context, reminders.Reminder) error { return nil }
func (s *taskStore) ListReminders(context.Context, reminders.ListFilter) ([]reminders.Reminder, error) {
	return []reminders.Reminder{s.task}, nil
}

func (s *taskStore) GetReminder(context.Context, string) (reminders.Reminder, bool, error) {
	return s.task, true, nil
}

func (s *taskStore) UpdateReminderDelivery(context.Context, string, time.Time, time.Time, reminders.State) error {
	return nil
}
func (s *taskStore) CancelReminder(context.Context, string) error { return nil }
func (s *taskStore) SetReminderState(context.Context, string, reminders.State, time.Time) error {
	return nil
}
func (s *taskStore) PauseTaskForFailures(context.Context, string, time.Time) error { return nil }
func (s *taskStore) UpdateReminder(context.Context, reminders.Reminder) error      { return nil }
func (s *taskStore) UpdateReminderLastDelivered(context.Context, string, time.Time) error {
	return nil
}

func (s *taskStore) RecordReminderOutcome(context.Context, string, reminders.Outcome, time.Time) (reminders.Reminder, error) {
	return s.task, nil
}

func (s *taskStore) ReopenOneShotTask(context.Context, string, reminders.State) (reminders.Reminder, error) {
	return reminders.Reminder{}, reminders.ErrNotReopenable
}

// taskBot is a runner that counts its runs and can hold them.
type taskBot struct {
	mu      sync.Mutex
	runs    int
	started chan struct{}
	hold    chan struct{}
	// stubborn makes a held run ignore the cancellation, like a run that is
	// still posting when the shutdown signal arrives.
	stubborn bool
	drain    time.Duration
	// outcome and runErr script a run's result; the zero values deliver.
	outcome reminders.Outcome
	runErr  error
	// tasks is what the scheduler handed over for the Retry button, failures
	// the failed runs it reported.
	tasks    bot.ScheduledTasks
	failures []reminders.RunResult
}

func (b *taskBot) RunScheduledTask(ctx context.Context, _ reminders.Reminder, _ time.Time, _ reminders.RunTrigger) (reminders.Outcome, error) {
	b.mu.Lock()
	b.runs++
	b.mu.Unlock()
	if b.started != nil {
		close(b.started)
	}
	if b.hold != nil {
		if b.stubborn {
			<-b.hold
		} else {
			select {
			case <-b.hold:
			case <-ctx.Done():
				return reminders.OutcomeFailed, ctx.Err()
			}
		}
	}

	if b.runErr != nil {
		return reminders.OutcomeFailed, b.runErr
	}
	if b.outcome != "" {
		return b.outcome, nil
	}

	return reminders.OutcomeDelivered, nil
}
func (b *taskBot) DrainTimeout() time.Duration { return b.drain }

func (b *taskBot) SetScheduledTasks(tasks bot.ScheduledTasks) {
	b.mu.Lock()
	b.tasks = tasks
	b.mu.Unlock()
}

func (b *taskBot) NotifyTaskFailure(_ context.Context, result reminders.RunResult) {
	b.mu.Lock()
	b.failures = append(b.failures, result)
	b.mu.Unlock()
}
func (b *taskBot) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.runs
}

func overdueTask() reminders.Reminder {
	return reminders.Reminder{
		ID: "task_1", Scope: state.ConversationScope{ChatID: -1001, TopicID: 5}, Kind: reminders.KindTask,
		Title: "t", Text: "t", Prompt: "p", State: reminders.StateActive,
		Schedule:  reminders.Schedule{Type: reminders.ScheduleTypeOneShot},
		NextDueAt: time.Now().Add(-time.Hour).UTC(),
	}
}

func startScheduler(t *testing.T, bot scheduledTaskBot, source state.AvailabilitySource) (*reminders.Service, <-chan struct{}, context.CancelFunc) {
	t.Helper()

	service := reminders.NewService(&taskStore{task: overdueTask()}, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	runtime := adminconfig.DefaultRuntimeSettings()
	admin := adminconfig.NewService(&settingsStubStore{global: adminconfig.GlobalSettings{ScheduledTasksEnabled: true, Runtime: &runtime}}, nil, nil)
	attachScheduledTasks(service, bot, source, admin)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = service.Run(ctx)
	}()
	t.Cleanup(cancel)

	return service, done, cancel
}

// An overdue task runs through the attached bot once history is available.
func TestAttachedSchedulerRunsADueTaskWhileHistoryIsAvailable(t *testing.T) {
	bot := &taskBot{drain: time.Second}
	startScheduler(t, bot, &fixedAvailability{state.Available})

	deadline := time.Now().Add(3 * time.Second)
	for bot.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if bot.count() != 1 {
		t.Fatalf("a due task must run once, runs = %d", bot.count())
	}
}

// While history is paused (the remote backend is down) a due task is deferred:
// nothing runs, however long the scheduler looks at it.
func TestAttachedSchedulerDefersADueTaskWhileHistoryIsPaused(t *testing.T) {
	bot := &taskBot{drain: time.Second}
	service, _, _ := startScheduler(t, bot, &fixedAvailability{state.Unavailable})

	time.Sleep(300 * time.Millisecond)
	if bot.count() != 0 || service.RunningTasks() != 0 {
		t.Fatalf("a paused history must defer the task: runs = %d, running = %d", bot.count(), service.RunningTasks())
	}
}

// Shutdown joins an in-flight run: the scheduler's Run returns only after the
// run ended, and joinScheduler waits for exactly that, so the run still has
// the bot, the previews and the stores while it winds down.
func TestShutdownWaitsForAnInFlightScheduledRun(t *testing.T) {
	bot := &taskBot{drain: 5 * time.Second, started: make(chan struct{}), hold: make(chan struct{}), stubborn: true}
	service, done, cancel := startScheduler(t, bot, &fixedAvailability{state.Available})

	select {
	case <-bot.started:
	case <-time.After(3 * time.Second):
		t.Fatal("the run never started")
	}
	if service.RunningTasks() != 1 {
		t.Fatalf("running = %d", service.RunningTasks())
	}

	cancel()
	joined := make(chan struct{})
	go func() {
		joinScheduler(done, service, bot.drain, slog.New(slog.NewTextHandler(io.Discard, nil)), func() { t.Error("a join that completed must not mark the bot as shutting down") })
		close(joined)
	}()

	select {
	case <-joined:
		t.Fatal("the join returned while a run was still in flight")
	case <-time.After(200 * time.Millisecond):
	}

	close(bot.hold)
	select {
	case <-joined:
	case <-time.After(3 * time.Second):
		t.Fatal("the join did not finish after the run ended")
	}
	if service.RunningTasks() != 0 {
		t.Fatalf("running = %d after the join", service.RunningTasks())
	}
}

// A scheduler that does not stop within the drain window is reported with the
// number of runs still going, and the shutdown goes on.
func TestJoinSchedulerGivesUpAfterTheDrainWindow(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))

	gaveUp := false
	start := time.Now()
	joinScheduler(make(chan struct{}), runningCount(2), 10*time.Millisecond, logger, func() { gaveUp = true })
	if !gaveUp {
		t.Fatal("giving up must mark the bot as shutting down")
	}

	if time.Since(start) < schedulerJoinMargin {
		t.Fatalf("the join must wait the drain window plus the margin, waited %s", time.Since(start))
	}
	if !strings.Contains(logs.String(), "running=2") {
		t.Fatalf("the warning must report the running count: %q", logs.String())
	}
}

// The scheduler bounds its own wait by the same drain window, so with a run that
// ignores the shutdown its Run returns before the join's deadline. The run still
// outlives the shutdown, and the bot must be told.
func TestJoinSchedulerMarksShutdownWhenARunOutlivesTheSchedulersDrain(t *testing.T) {
	bot := &taskBot{drain: 50 * time.Millisecond, started: make(chan struct{}), hold: make(chan struct{}), stubborn: true}
	service, done, cancel := startScheduler(t, bot, &fixedAvailability{state.Available})
	defer close(bot.hold)

	select {
	case <-bot.started:
	case <-time.After(3 * time.Second):
		t.Fatal("the run never started")
	}

	cancel()
	gaveUp := false
	joinScheduler(done, service, bot.drain, slog.New(slog.NewTextHandler(io.Discard, nil)), func() { gaveUp = true })

	select {
	case <-done:
	default:
		t.Fatal("setup: the scheduler was expected to return within the join's deadline")
	}
	if service.RunningTasks() != 1 {
		t.Fatalf("setup: running = %d, want the run still going", service.RunningTasks())
	}
	if !gaveUp {
		t.Fatal("a run that outlived the drain must mark the bot as shutting down")
	}
}

type runningCount int

func (r runningCount) RunningTasks() int { return int(r) }

// Attaching the bot gives it the scheduler for the Retry button, and a failed
// run (here an admin's Retry) reaches the bot as a failure to announce,
// exactly once.
func TestAttachedSchedulerHandsTheBotTheRetryServiceAndReportsFailures(t *testing.T) {
	taskRunner := &taskBot{drain: time.Second, runErr: context.DeadlineExceeded}
	failed := overdueTask()
	failed.LastOutcome = reminders.OutcomeFailed
	service := reminders.NewService(&taskStore{task: failed}, nil, []int64{9}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	runtime := adminconfig.DefaultRuntimeSettings()
	admin := adminconfig.NewService(&settingsStubStore{global: adminconfig.GlobalSettings{ScheduledTasksEnabled: true, Runtime: &runtime}}, nil, nil)
	attachScheduledTasks(service, taskRunner, &fixedAvailability{state.Available}, admin)

	taskRunner.mu.Lock()
	tasks := taskRunner.tasks
	taskRunner.mu.Unlock()
	if tasks == nil {
		t.Fatal("the bot was not given the scheduler for its Retry button")
	}
	task, err := tasks.AdminGet(context.Background(), "task_1")
	if err != nil || task.ID != "task_1" {
		t.Fatalf("AdminGet = %+v, %v", task, err)
	}
	if !tasks.CanManage(task, 9) || tasks.CanManage(task, 10) {
		t.Fatal("CanManage must follow the scheduler's admin list")
	}

	result, err := tasks.RetryFailed(context.Background(), "task_1", 9, task.FailureStamp())
	if err != nil || !result.Failed() {
		t.Fatalf("RetryFailed = %+v, %v", result, err)
	}
	taskRunner.mu.Lock()
	defer taskRunner.mu.Unlock()
	if len(taskRunner.failures) != 1 || taskRunner.failures[0].Task.ID != "task_1" {
		t.Fatalf("the failure must be reported once, got %+v", taskRunner.failures)
	}
}

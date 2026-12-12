package reminders

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/state"
)

// removeInFlight is one way of removing a one-shot task whose run is going.
type removeInFlight struct {
	name   string
	remove func(h *taskHarness) (changed bool, err error)
}

var removalWays = []removeInFlight{
	{"creator through the tool", func(h *taskHarness) (bool, error) {
		_, err := h.svc.RemoveReminder(context.Background(), state.ConversationScope{ChatID: -100, TopicID: 9}, 7, "task_once")

		return err == nil, err
	}},
	{"admin", func(h *taskHarness) (bool, error) {
		result, err := h.svc.AdminRemove(context.Background(), "task_once", updateAdminID)

		return result.Changed, err
	}},
}

// A one-shot is done at dispatch, so removing it while its run is in flight
// used to be refused (not found) and a failure then reopened it. The removal
// now succeeds and sticks.
func TestRemovingAnInFlightOneShotSticksWhenTheRunFails(t *testing.T) {
	for _, way := range removalWays {
		t.Run(way.name, func(t *testing.T) {
			h, _ := newTaskHarness(t, &senderStub{})
			notifier := &failureNotifierStub{}
			h.svc.AttachFailureNotifier(notifier)
			gate := make(chan struct{})
			h.runner.gate = gate
			h.failing()
			seed(h.svc, h.store, oneShotTask("task_once", stateNow.Add(-time.Hour)))

			h.svc.processDue(context.Background())
			waitStarted(t, h.runner)

			changed, err := way.remove(h)
			if err != nil || !changed {
				t.Fatalf("removing an in-flight one-shot = changed %v, %v; want it to succeed", changed, err)
			}
			// A second removal finds nothing to do.
			if changed, _ := way.remove(h); changed {
				t.Error("the removal of an already removed in-flight task changed it again")
			}

			close(gate)
			h.svc.taskRuns.Wait()

			if got := h.stored("task_once"); got.State != StateDone || h.store.reopenCalls != 0 {
				t.Fatalf("stored = %+v, reopened %d times, want done and never reopened", got, h.store.reopenCalls)
			}
			if _, ok := h.memory("task_once"); ok {
				t.Error("a removed task came back into the working set")
			}
			if len(notifier.all()) != 0 {
				t.Errorf("a removed task raised a failure notice: %+v", notifier.all())
			}
			if h.svc.RunningTasks() != 0 {
				t.Error("the in-flight mark was not cleared")
			}
		})
	}
}

// Shutdown interrupts the run; the removed one-shot is not reopened to run
// again after the restart.
func TestRemovingAnInFlightOneShotSticksWhenTheRunIsInterrupted(t *testing.T) {
	for _, way := range removalWays {
		t.Run(way.name, func(t *testing.T) {
			h, _ := newTaskHarness(t, &senderStub{})
			h.runner.fn = func(ctx context.Context) (Outcome, error) {
				<-ctx.Done()

				return "", errors.New("llm request aborted")
			}
			h.store.items["task_once"] = oneShotTask("task_once", stateNow.Add(-time.Hour))

			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- h.svc.Run(ctx) }()
			waitStarted(t, h.runner)

			if changed, err := way.remove(h); err != nil || !changed {
				t.Fatalf("removing an in-flight one-shot = changed %v, %v", changed, err)
			}
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Run() = %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("Run() did not return")
			}

			if got := h.stored("task_once"); got.State != StateDone || h.store.reopenCalls != 0 {
				t.Fatalf("stored = %+v, reopened %d times, want done and never reopened", got, h.store.reopenCalls)
			}
		})
	}
}

// Without a removal an interrupted or failed one-shot is still reopened (the
// guard above must not weaken that).
func TestAnInFlightOneShotIsStillReopenedWithoutARemoval(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.failing()
	seed(h.svc, h.store, oneShotTask("task_once", stateNow.Add(-time.Hour)))

	h.scheduledRun(t)

	if got := h.stored("task_once"); got.State != StateFailed || h.store.reopenCalls != 1 {
		t.Fatalf("stored = %+v, reopened %d times, want failed after one reopen", got, h.store.reopenCalls)
	}
}

// Only the creator or an admin may remove it, and only an in-flight one-shot
// is removable once done: a finished one stays not found.
func TestRemovingAnInFlightOneShotKeepsTheChecks(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	gate := make(chan struct{})
	h.runner.gate = gate
	seed(h.svc, h.store, oneShotTask("task_once", stateNow.Add(-time.Hour)))
	h.svc.processDue(context.Background())
	waitStarted(t, h.runner)

	scope := state.ConversationScope{ChatID: -100, TopicID: 9}
	if _, err := h.svc.RemoveReminder(context.Background(), scope, 555, "task_once"); !errors.Is(err, ErrReminderForbidden) {
		t.Errorf("a stranger removing it = %v, want ErrReminderForbidden", err)
	}
	if _, err := h.svc.RemoveReminder(context.Background(), state.ConversationScope{ChatID: -200}, 7, "task_once"); !errors.Is(err, ErrReminderNotFound) {
		t.Errorf("another chat removing it = %v, want ErrReminderNotFound", err)
	}
	if _, err := h.svc.UpdateReminder(context.Background(), scope, 7, "task_once", UpdateRequest{ScheduleType: "one_shot", RunAt: stateNow.Add(time.Hour).Format(time.RFC3339)}); !errors.Is(err, ErrReminderNotFound) {
		t.Errorf("updating an in-flight one-shot = %v, want ErrReminderNotFound", err)
	}

	close(gate)
	h.svc.taskRuns.Wait()
	if _, err := h.svc.RemoveReminder(context.Background(), scope, 7, "task_once"); !errors.Is(err, ErrReminderNotFound) {
		t.Errorf("removing a finished one-shot = %v, want ErrReminderNotFound", err)
	}
}

// RunNow on a one-shot whose run is in flight answers busy, not "not found".
func TestRunNowOnAnInFlightOneShotIsBusy(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	gate := make(chan struct{})
	h.runner.gate = gate
	seed(h.svc, h.store, oneShotTask("task_once", stateNow.Add(-time.Hour)))

	h.svc.processDue(context.Background())
	waitStarted(t, h.runner)

	if _, err := h.svc.RunNow(context.Background(), "task_once", 99); !errors.Is(err, ErrTaskBusy) {
		t.Fatalf("RunNow() on an in-flight one-shot = %v, want ErrTaskBusy", err)
	}
	close(gate)
	h.svc.taskRuns.Wait()

	if _, err := h.svc.RunNow(context.Background(), "task_once", 99); !errors.Is(err, ErrReminderNotFound) {
		t.Fatalf("RunNow() on the finished one-shot = %v, want ErrReminderNotFound", err)
	}
}

// A new schedule on a failed one-shot task brings it back: active, due at the
// new time, picked up by the scheduler.
func TestUpdatingAFailedOneShotReactivatesIt(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	h.failing()
	seed(h.svc, h.store, oneShotTask("task_once", stateNow.Add(-time.Hour)))
	h.scheduledRun(t)
	if got := h.stored("task_once"); got.State != StateFailed {
		t.Fatalf("setup: state = %s, want failed", got.State)
	}

	scope := state.ConversationScope{ChatID: -100, TopicID: 9}
	runAt := stateNow.Add(2 * time.Hour)
	updated, err := h.svc.UpdateReminder(context.Background(), scope, 7, "task_once", UpdateRequest{ScheduleType: "one_shot", RunAt: runAt.Format(time.RFC3339)})
	if err != nil {
		t.Fatalf("UpdateReminder() = %v", err)
	}
	if updated.State != StateActive || !updated.NextDueAt.Equal(runAt) {
		t.Fatalf("updated = %+v, want active due at %s", updated, runAt)
	}
	if got := h.stored("task_once"); got.State != StateActive || !got.NextDueAt.Equal(runAt) || got.Counters.Failed != 1 {
		t.Fatalf("stored = %+v, want active at the new time with its counters kept", got)
	}
	if mem, ok := h.memory("task_once"); !ok || mem.State != StateActive {
		t.Fatalf("in memory = %+v %v, want the active task", mem, ok)
	}
	if wait := h.svc.nextWait(); wait < 0 {
		t.Fatal("the scheduler does not wait for the reactivated task")
	}

	// It runs at the new time, and success completes it as for any one-shot.
	h.succeeding()
	h.clock.advance(3 * time.Hour)
	h.scheduledRun(t)
	if got := h.stored("task_once"); got.State != StateDone || got.Counters.Delivered != 1 {
		t.Fatalf("after the run: %+v, want done", got)
	}
}

// A paused task stays paused when its schedule changes.
func TestUpdatingAPausedTaskKeepsItPaused(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	task := scheduledTask("task_a", stateNow.Add(time.Hour))
	task.State = StatePaused
	seed(h.svc, h.store, task)

	updated, err := h.svc.UpdateReminder(context.Background(), state.ConversationScope{ChatID: -100, TopicID: 9}, 7, "task_a", UpdateRequest{
		ScheduleType: "interval_days", IntervalValue: 2, RunAt: stateNow.Add(5 * time.Hour).Format(time.RFC3339),
	})
	if err != nil || updated.State != StatePaused {
		t.Fatalf("UpdateReminder() = %+v, %v, want the task to stay paused", updated, err)
	}
}

// A panic's value can carry prompt or chat text: the failure it becomes names
// only the panic, in the log and in the error.
func TestRunnerPanicValueIsNotRecorded(t *testing.T) {
	h, logs := newTaskHarness(t, &senderStub{})
	h.runner.panics = true
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))

	h.scheduledRun(t)

	out := logs.String()
	if strings.Contains(out, "runner exploded") {
		t.Fatalf("the panic value reached the logs:\n%s", out)
	}
	if !strings.Contains(out, `error="scheduled task runner panicked"`) {
		t.Fatalf("the failure does not carry the fixed message:\n%s", out)
	}
}

// The runner's own timeout (at most the setting's maximum) always fires before
// the backstop.
func TestRunBackstopExceedsTheLargestTaskTimeout(t *testing.T) {
	if taskRunBackstop <= adminconfig.MaxScheduledTaskTimeout {
		t.Fatalf("taskRunBackstop = %s, want more than the largest scheduled_task_timeout %s", taskRunBackstop, adminconfig.MaxScheduledTaskTimeout)
	}
}

// A reminder whose schedule cannot be computed is backed off instead of being
// retried in a tight loop.
func TestReminderWithAnUncomputableScheduleIsBackedOff(t *testing.T) {
	store, sender := newStoreStub(), &senderStub{}
	svc := newStateService(store, sender)
	broken := oneShot("rem_broken", stateNow.Add(-time.Hour), StateActive)
	broken.Schedule = Schedule{Type: "bogus"}
	seed(svc, store, broken)

	svc.processDue(context.Background())

	svc.mu.Lock()
	attempt := svc.nextAttempt["rem_broken"]
	svc.mu.Unlock()
	if !attempt.After(svc.now()) {
		t.Fatalf("nextAttempt = %s, want a backoff after now", attempt)
	}
	if len(sender.sent) != 0 {
		t.Errorf("sent %d messages for a broken schedule", len(sender.sent))
	}
	if wait := svc.nextWait(); wait == 0 {
		t.Error("nextWait() = 0: the loop would spin on the broken reminder")
	}
}

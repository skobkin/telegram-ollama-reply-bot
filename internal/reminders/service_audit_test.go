package reminders

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
)

// auditSpy collects the events the admin actions report, with the source of
// the context they were recorded under.
type auditSpy struct {
	events  []audit.Event
	sources []audit.Source
	err     error
}

func (s *auditSpy) Record(ctx context.Context, event audit.Event) error {
	if s.err != nil {
		return s.err
	}
	source, _ := audit.SourceFrom(ctx)
	s.events = append(s.events, event)
	s.sources = append(s.sources, source)

	return nil
}

func TestAdminActionsRecordOneEventEach(t *testing.T) {
	store := newStoreStub()
	svc := newStateService(store, &senderStub{})
	spy := &auditSpy{}
	svc.SetAuditRecorder(spy)
	seed(svc, store, oneShot("rem_a", stateNow.Add(time.Hour), StateActive))
	seed(svc, store, oneShot("rem_b", stateNow.Add(time.Hour), StateActive))
	ctx := audit.WithSource(context.Background(), audit.SourceWeb)

	steps := []struct {
		name   string
		call   func() (ActionResult, error)
		action string
		target string
	}{
		{"pause", func() (ActionResult, error) { return svc.Pause(ctx, "rem_a", 42) }, audit.ActionSchedulePause, "rem_a"},
		{"resume", func() (ActionResult, error) { return svc.Resume(ctx, "rem_a", 42, stateNow) }, audit.ActionScheduleResume, "rem_a"},
		{"remove", func() (ActionResult, error) { return svc.AdminRemove(ctx, "rem_b", 42) }, audit.ActionScheduleRemove, "rem_b"},
	}
	for i, step := range steps {
		if res, err := step.call(); err != nil || !res.Changed {
			t.Fatalf("%s = %+v, %v", step.name, res, err)
		}
		if len(spy.events) != i+1 {
			t.Fatalf("after %s: %d events, want %d: %+v", step.name, len(spy.events), i+1, spy.events)
		}

		got := spy.events[i]
		if got.Action != step.action || got.Target != step.target || got.ActorID != 42 ||
			got.Scope != audit.ScopeChat || got.ChatID != -100 || got.OldValue != "" || got.NewValue != "" || got.Detail != "" {
			t.Errorf("%s event = %+v", step.name, got)
		}
		if spy.sources[i] != audit.SourceWeb {
			t.Errorf("%s source = %q, want web", step.name, spy.sources[i])
		}
	}
}

func TestNoOpAdminActionsRecordNothing(t *testing.T) {
	store := newStoreStub()
	svc := newStateService(store, &senderStub{})
	spy := &auditSpy{}
	svc.SetAuditRecorder(spy)
	seed(svc, store, oneShot("rem_a", stateNow.Add(time.Hour), StateActive))
	seed(svc, store, oneShot("rem_p", stateNow.Add(time.Hour), StatePaused))
	store.items["rem_d"] = oneShot("rem_d", stateNow.Add(time.Hour), StateDone)
	ctx := context.Background()

	_, _ = svc.Resume(ctx, "rem_a", 1, stateNow)
	_, _ = svc.Pause(ctx, "rem_p", 1)
	_, _ = svc.Pause(ctx, "rem_d", 1)
	_, _ = svc.Resume(ctx, "rem_d", 1, stateNow)
	_, _ = svc.AdminRemove(ctx, "rem_d", 1)
	if _, err := svc.Pause(ctx, "rem_missing", 1); !errors.Is(err, ErrReminderNotFound) {
		t.Fatalf("Pause(missing) = %v", err)
	}

	if len(spy.events) != 0 {
		t.Fatalf("recorded events for no-ops or failures: %+v", spy.events)
	}
}

func TestAdminActionsWorkWithoutARecorder(t *testing.T) {
	store := newStoreStub()
	svc := newStateService(store, &senderStub{})
	seed(svc, store, oneShot("rem_a", stateNow.Add(time.Hour), StateActive))

	if res, err := svc.Pause(context.Background(), "rem_a", 1); err != nil || !res.Changed {
		t.Fatalf("Pause() = %+v, %v", res, err)
	}
}

func TestARecorderFailureNeitherFailsNorUndoesTheAction(t *testing.T) {
	var logs strings.Builder
	store := newStoreStub()
	svc := NewService(store, &senderStub{}, []int64{updateAdminID}, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	svc.now = func() time.Time { return stateNow }
	svc.SetAuditRecorder(&auditSpy{err: errors.New("audit store unavailable: secret-value-3")})
	seed(svc, store, oneShot("rem_a", stateNow.Add(time.Hour), StateActive))

	res, err := svc.Pause(context.Background(), "rem_a", 424242)
	if err != nil || !res.Changed {
		t.Fatalf("an audit failure must not fail the action: %+v, %v", res, err)
	}
	if store.items["rem_a"].State != StatePaused {
		t.Fatalf("the action must stand, state = %q", store.items["rem_a"].State)
	}

	logged := logs.String()
	if !strings.Contains(logged, "level=ERROR") || !strings.Contains(logged, "action=schedule.pause") || !strings.Contains(logged, "reason=store_error") {
		t.Fatalf("expected an error log naming the action and reason, got %q", logged)
	}
	for _, leaked := range []string{"424242", "secret-value-3", "rem_a", "text rem_a"} {
		if strings.Contains(logged, leaked) {
			t.Errorf("the audit failure log leaks %q: %q", leaked, logged)
		}
	}
}

// RunNow records schedule.run for an accepted run by an administrator, with
// the actor, the interface of the context, the task's chat and its ID; a
// refused run (a reminder, a busy task) records nothing.
func TestRunNowRecordsOneScheduleRunEvent(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	spy := &auditSpy{}
	h.svc.SetAuditRecorder(spy)
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(6*time.Hour)))
	seed(h.svc, h.store, oneShot("rem_r", stateNow.Add(time.Hour), StateActive))

	if _, err := h.svc.RunNow(audit.WithSource(context.Background(), audit.SourceTelegram), "task_a", updateAdminID); err != nil {
		t.Fatalf("RunNow() = %v", err)
	}
	if _, err := h.svc.RunNow(audit.WithSource(context.Background(), audit.SourceWeb), "task_a", updateAdminID); err != nil {
		t.Fatalf("RunNow() = %v", err)
	}
	if _, err := h.svc.RunNow(context.Background(), "rem_r", 79); !errors.Is(err, ErrNotATask) {
		t.Fatalf("RunNow(reminder) = %v, want ErrNotATask", err)
	}
	if _, err := h.svc.RunNow(context.Background(), "task_missing", 79); !errors.Is(err, ErrReminderNotFound) {
		t.Fatalf("RunNow(missing) = %v", err)
	}

	if len(spy.events) != 2 {
		t.Fatalf("recorded %d events, want 2 (refusals record nothing): %+v", len(spy.events), spy.events)
	}
	for i, want := range []struct {
		actor  int64
		source audit.Source
	}{{updateAdminID, audit.SourceTelegram}, {updateAdminID, audit.SourceWeb}} {
		got := spy.events[i]
		if got.Action != audit.ActionScheduleRun || got.Target != "task_a" || got.ActorID != want.actor ||
			got.Scope != audit.ScopeChat || got.ChatID != -100 || got.OldValue != "" || got.NewValue != "" || got.Detail != "" {
			t.Errorf("event %d = %+v", i, got)
		}
		if spy.sources[i] != want.source {
			t.Errorf("event %d source = %q, want %q", i, spy.sources[i], want.source)
		}
	}
}

// A refusal because the task is already running records nothing, and neither
// does a task run the scheduler started by itself.
func TestOnlyManualRunsAreAudited(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	spy := &auditSpy{}
	h.svc.SetAuditRecorder(spy)
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(-time.Hour)))

	h.scheduledRun(t)

	if len(spy.events) != 0 {
		t.Fatalf("a scheduled run recorded %+v", spy.events)
	}
}

// A creator's Retry is the owner acting on their own task, like removing it
// through the model: it is not audited. An administrator's run is, whoever
// created the task.
func TestOnlyAnAdministratorsRunIsAudited(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	spy := &auditSpy{}
	h.svc.SetAuditRecorder(spy)
	task := scheduledTask("task_a", stateNow.Add(6*time.Hour))
	seed(h.svc, h.store, task)
	ctx := audit.WithSource(context.Background(), audit.SourceTelegram)

	if _, err := h.svc.RunNow(ctx, "task_a", task.CreatorUserID); err != nil {
		t.Fatalf("creator's RunNow() = %v", err)
	}
	if h.runner.calls == nil || len(spy.events) != 0 {
		t.Fatalf("the creator's run must happen and record nothing: runs %d, events %+v", len(h.runner.calls), spy.events)
	}

	if _, err := h.svc.RunNow(ctx, "task_a", updateAdminID); err != nil {
		t.Fatalf("admin's RunNow() = %v", err)
	}
	if len(spy.events) != 1 || spy.events[0].ActorID != updateAdminID || spy.events[0].Action != audit.ActionScheduleRun {
		t.Fatalf("events = %+v, want one schedule.run by the admin", spy.events)
	}
}

// A caller whose context ends during the wait learns the run was accepted and
// goes on: the error wraps ErrRunInProgress and the context's error.
func TestRunNowWaitEndingReportsTheRunInProgress(t *testing.T) {
	h, _ := newTaskHarness(t, &senderStub{})
	gate := make(chan struct{})
	h.runner.gate = gate
	seed(h.svc, h.store, scheduledTask("task_a", stateNow.Add(6*time.Hour)))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	_, err := h.svc.RunNow(ctx, "task_a", updateAdminID)
	if !errors.Is(err, ErrRunInProgress) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RunNow() = %v, want ErrRunInProgress wrapping the deadline", err)
	}

	close(gate)
	h.svc.taskRuns.Wait()
}

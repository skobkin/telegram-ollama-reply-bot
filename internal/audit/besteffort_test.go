package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

type codedError struct{ code int }

func (e codedError) Error() string { return fmt.Sprintf("database said secret-value-9 (%d)", e.code) }
func (e codedError) Code() int     { return e.code }

type failingRecorder struct {
	err    error
	events []Event
}

func (r *failingRecorder) Record(_ context.Context, event Event) error {
	if r.err != nil {
		return r.err
	}
	r.events = append(r.events, event)

	return nil
}

func TestFailureReasonNamesTheKindWithoutTheErrorText(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"canceled", fmt.Errorf("record: %w", context.Canceled), "canceled"},
		{"deadline", fmt.Errorf("record: %w", context.DeadlineExceeded), "deadline_exceeded"},
		{"invalid", fmt.Errorf("record: %w", ErrScopeChatID), "invalid_event"},
		{"busy", fmt.Errorf("record: %w", codedError{5}), "database_busy"},
		{"locked extended", fmt.Errorf("record: %w", codedError{6 | 1<<8}), "database_locked"},
		{"disk full", fmt.Errorf("record: %w", codedError{13}), "disk_full"},
		{"io", fmt.Errorf("record: %w", codedError{10 | 2<<8}), "disk_io_error"},
		{"other code", codedError{1}, "database_error"},
		{"plain", errors.New("boom secret-value-9"), "store_error"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := FailureReason(tt.err)
			if got != tt.want {
				t.Fatalf("FailureReason = %q, want %q", got, tt.want)
			}
			if strings.Contains(got, "secret") {
				t.Fatalf("the reason leaks error text: %q", got)
			}
		})
	}
}

func TestRecordBestEffortSetsTheActorAndNeverFails(t *testing.T) {
	t.Parallel()

	rec := &failingRecorder{}
	RecordBestEffort(context.Background(), rec, nil, 77, Event{Action: ActionStatsReset})
	if len(rec.events) != 1 || rec.events[0].ActorID != 77 {
		t.Fatalf("events = %+v", rec.events)
	}

	// A nil recorder is off.
	RecordBestEffort(context.Background(), nil, nil, 77, Event{Action: ActionStatsReset})

	var logs strings.Builder
	rec = &failingRecorder{err: fmt.Errorf("record: %w", codedError{13})}
	RecordBestEffort(context.Background(), rec, slog.New(slog.NewTextHandler(&logs, nil)), 424242, Event{Action: ActionStatsReset, NewValue: "hidden"})

	logged := logs.String()
	for _, want := range []string{"level=ERROR", "action=stats.reset", "reason=disk_full"} {
		if !strings.Contains(logged, want) {
			t.Errorf("log %q lacks %q", logged, want)
		}
	}
	for _, leaked := range []string{"424242", "hidden", "secret-value-9"} {
		if strings.Contains(logged, leaked) {
			t.Errorf("log leaks %q: %q", leaked, logged)
		}
	}
}

type ctxSpy struct {
	ctxErr error
	source Source
}

func (r *ctxSpy) Record(ctx context.Context, _ Event) error {
	r.ctxErr = ctx.Err()
	r.source, _ = SourceFrom(ctx)

	return nil
}

func TestRecordBestEffortSurvivesACanceledRequest(t *testing.T) {
	t.Parallel()

	// A client that disconnects after the change was stored cancels the
	// request context; the event must still be written, with its source.
	ctx, cancel := context.WithCancel(WithSource(context.Background(), SourceWeb))
	cancel()

	spy := &ctxSpy{}
	RecordBestEffort(ctx, spy, nil, 1, Event{Action: ActionStatsReset})

	if spy.ctxErr != nil {
		t.Errorf("recorder context is canceled: %v", spy.ctxErr)
	}
	if spy.source != SourceWeb {
		t.Errorf("source = %q, want %q", spy.source, SourceWeb)
	}
}

// reportingRecorder fails every write and keeps what it is told about it.
type reportingRecorder struct {
	failingRecorder

	reported []error
}

func (r *reportingRecorder) ReportRecordFailure(err error) { r.reported = append(r.reported, err) }

func TestRecordBestEffortReportsOnlyActionAndReason(t *testing.T) {
	t.Parallel()

	rec := &reportingRecorder{failingRecorder: failingRecorder{err: fmt.Errorf("record: %w", codedError{13})}}
	RecordBestEffort(context.Background(), rec, slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), 424242,
		Event{Action: ActionSettingSet, Target: "language", OldValue: "old-secret-5", NewValue: "new-secret-5", Detail: "detail-secret-5"})

	if len(rec.reported) != 1 {
		t.Fatalf("reported %d failures, want 1", len(rec.reported))
	}

	var failure RecordFailure
	if !errors.As(rec.reported[0], &failure) || failure.Action != ActionSettingSet || failure.Reason != "disk_full" {
		t.Fatalf("reported %#v, want a RecordFailure for setting.set / disk_full", rec.reported[0])
	}

	if want := "audit record failed: action=setting.set reason=disk_full"; rec.reported[0].Error() != want {
		t.Errorf("report text = %q, want %q", rec.reported[0].Error(), want)
	}

	// The report is a leaf: it must not give access to the raw error.
	if errors.Unwrap(rec.reported[0]) != nil || errors.As(rec.reported[0], new(codedError)) {
		t.Errorf("the report wraps the underlying error")
	}

	for _, leaked := range []string{"424242", "secret-5", "secret-value-9", "language"} {
		if strings.Contains(fmt.Sprintf("%v %+v %#v", rec.reported[0], rec.reported[0], rec.reported[0]), leaked) {
			t.Errorf("the report leaks %q", leaked)
		}
	}
}

func TestRecordBestEffortSkipsReportingCancellations(t *testing.T) {
	t.Parallel()

	rec := &reportingRecorder{failingRecorder: failingRecorder{err: fmt.Errorf("record: %w", context.Canceled)}}
	RecordBestEffort(context.Background(), rec, slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), 1, Event{Action: ActionStatsReset})

	if len(rec.reported) != 0 {
		t.Errorf("a cancellation was reported: %v", rec.reported)
	}
}

// The write runs on a detached context, so a deadline is the audit's own
// timeout (a database blocked behind the single connection) and is reported.
func TestRecordBestEffortReportsItsOwnDeadline(t *testing.T) {
	t.Parallel()

	rec := &reportingRecorder{failingRecorder: failingRecorder{err: fmt.Errorf("record: %w", context.DeadlineExceeded)}}
	RecordBestEffort(context.Background(), rec, slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), 1, Event{Action: ActionStatsReset})

	if len(rec.reported) != 1 {
		t.Fatalf("reported %d failures, want 1: %v", len(rec.reported), rec.reported)
	}

	if want := "audit record failed: action=" + string(ActionStatsReset) + " reason=deadline_exceeded"; rec.reported[0].Error() != want {
		t.Errorf("report = %q, want %q", rec.reported[0].Error(), want)
	}
}

func TestServiceReportsThroughItsReporter(t *testing.T) {
	t.Parallel()

	svc := NewService(nil, nil)

	// No reporter is a no-op.
	svc.ReportRecordFailure(RecordFailure{Action: "a", Reason: "r"})

	var got []error
	svc.SetFailureReporter(func(err error) { got = append(got, err) })
	svc.ReportRecordFailure(RecordFailure{Action: "a", Reason: "r"})

	if len(got) != 1 {
		t.Fatalf("reporter called %d times, want 1", len(got))
	}

	svc.SetFailureReporter(nil)
	svc.ReportRecordFailure(RecordFailure{Action: "a", Reason: "r"})

	if len(got) != 1 {
		t.Errorf("a cleared reporter was still called")
	}
}

type deadlineSpy struct{ hasDeadline bool }

func (r *deadlineSpy) Record(ctx context.Context, _ Event) error {
	_, r.hasDeadline = ctx.Deadline()

	return nil
}

func TestRecordBestEffortBoundsTheWrite(t *testing.T) {
	t.Parallel()

	spy := &deadlineSpy{}
	RecordBestEffort(context.Background(), spy, nil, 1, Event{Action: ActionStatsReset})

	if !spy.hasDeadline {
		t.Error("the write has no time bound")
	}
}

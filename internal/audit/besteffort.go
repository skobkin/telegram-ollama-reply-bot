package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// recordTimeout bounds one best-effort write. The write is detached from the
// request's cancellation and deadline and runs while services hold their
// write lock, so it needs a bound of its own.
const recordTimeout = 5 * time.Second

// RecordFailure is what a failed audit write is reported as. It carries the
// action and a value-free reason word only, and deliberately does not wrap the
// underlying error, whose text could echo event values.
type RecordFailure struct {
	Action string
	Reason string
}

// Error implements error.
func (f RecordFailure) Error() string {
	return fmt.Sprintf("audit record failed: action=%s reason=%s", f.Action, f.Reason)
}

// FailureReporter is implemented by a Recorder that wants to hear about failed
// writes, for example to send them to an error tracker. RecordBestEffort calls
// it after logging, with a RecordFailure.
type FailureReporter interface {
	ReportRecordFailure(err error)
}

// RecordBestEffort reports one change to the recorder and never fails: audit
// logging must not undo or block the action it describes. A nil recorder
// turns auditing off. A failure is logged at Error with the action and a
// value-free reason (FailureReason) only: no values, no actor and no raw
// error text, which could echo them. A nil logger uses slog.Default().
//
// The change being described has already happened, so the record is written
// with the context detached from cancellation (values such as the source are
// kept): a client that disconnects after the store write must not drop the
// event.
func RecordBestEffort(ctx context.Context, recorder Recorder, logger *slog.Logger, actorID int64, event Event) {
	if recorder == nil {
		return
	}

	event.ActorID = actorID

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()

	err := recorder.Record(ctx, event)
	if err == nil {
		return
	}

	if logger == nil {
		logger = slog.Default()
	}
	reason := FailureReason(err)
	logger.ErrorContext(ctx, "cannot record the administrative action in the audit log",
		"action", event.Action, "reason", reason)

	// The write runs on a detached context, so a deadline here is the audit's
	// own timeout (a database blocked behind the single connection), which
	// operators must see; only a cancellation is skipped.
	if reason == reasonCanceled {
		return
	}

	if reporter, ok := recorder.(FailureReporter); ok {
		reporter.ReportRecordFailure(RecordFailure{Action: event.Action, Reason: reason})
	}
}

const (
	reasonCanceled = "canceled"
	reasonDeadline = "deadline_exceeded"
)

// FailureReason classifies a Record failure for the log, so an operator can
// tell a full disk from a locked database without the error text, which may
// carry event values. It returns a fixed word, never part of err.Error().
func FailureReason(err error) string {
	var coded interface{ Code() int }

	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return reasonCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return reasonDeadline
	case errors.Is(err, ErrNoAction), errors.Is(err, ErrInvalidScope),
		errors.Is(err, ErrScopeChatID), errors.Is(err, ErrInvalidSource):
		return "invalid_event"
	case errors.As(err, &coded):
		return sqliteReason(coded.Code())
	default:
		return "store_error"
	}
}

// sqliteReason names the SQLite result code of a failure. The extended code's
// low byte is the primary one.
func sqliteReason(code int) string {
	switch code & 0xff {
	case 5:
		return "database_busy"
	case 6:
		return "database_locked"
	case 8:
		return "database_read_only"
	case 10:
		return "disk_io_error"
	case 11, 26:
		return "database_corrupt"
	case 13:
		return "disk_full"
	case 14:
		return "cannot_open_database"
	default:
		return "database_error"
	}
}

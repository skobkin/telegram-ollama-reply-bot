package audit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Errors returned by Record for events that cannot be stored.
var (
	ErrNoAction      = errors.New("audit event has no action")
	ErrInvalidScope  = errors.New("audit event scope must be global or chat")
	ErrScopeChatID   = errors.New("audit event chat ID does not match its scope")
	ErrInvalidSource = errors.New("audit event has an unknown source value")
)

// Service records, lists and prunes audit events over a Store.
type Service struct {
	store Store
	clock func() time.Time
	// report receives failed best-effort writes (see SetFailureReporter).
	report func(error)
}

var (
	_ Recorder        = (*Service)(nil)
	_ FailureReporter = (*Service)(nil)
)

// SetFailureReporter installs where RecordBestEffort reports a failed write,
// as a RecordFailure (action and reason only); nil reports nowhere. Set it
// once at wiring time, before the service is used.
func (s *Service) SetFailureReporter(report func(error)) {
	s.report = report
}

// ReportRecordFailure implements FailureReporter.
func (s *Service) ReportRecordFailure(err error) {
	if s.report != nil {
		s.report(err)
	}
}

// NewService returns a service over the store. A nil clock uses time.Now.
func NewService(store Store, clock func() time.Time) *Service {
	if clock == nil {
		clock = time.Now
	}

	return &Service{store: store, clock: clock}
}

// Record validates and stores one event. The time defaults to now and the
// source to the one carried by ctx (WithSource), else SourceUnknown; target, values and detail are
// cut to MaxValueRunes as a last guard, so no caller can store long text; a
// value with a line break is replaced by its Summarize fingerprint.
// Callers decide what a failure means; services treat it as best-effort.
func (s *Service) Record(ctx context.Context, event Event) error {
	if event.Source == "" {
		event.Source, _ = SourceFrom(ctx)
	}
	if event.Source == "" {
		event.Source = SourceUnknown
	}
	if err := validate(event); err != nil {
		return err
	}
	if event.At.IsZero() {
		event.At = s.clock()
	}
	event.At = event.At.UTC()
	event.Target = Truncate(event.Target)
	event.OldValue = storedValue(event.OldValue)
	event.NewValue = storedValue(event.NewValue)
	event.Detail = Truncate(event.Detail)

	if _, err := s.store.InsertAuditEvent(ctx, event); err != nil {
		return fmt.Errorf("record audit event: %w", err)
	}

	return nil
}

// storedValue is the last guard on a value: a multiline value (a prompt or
// instructions) is kept as its fingerprint only, even when a caller forgot to
// summarize it; anything else is cut to the length limit.
func storedValue(value string) string {
	if strings.ContainsAny(value, "\r\n") {
		return Summarize(value)
	}

	return Truncate(value)
}

func validate(event Event) error {
	switch {
	case event.Action == "":
		return ErrNoAction
	case event.Scope != ScopeGlobal && event.Scope != ScopeChat:
		return ErrInvalidScope
	case event.Scope == ScopeGlobal && event.ChatID != 0, event.Scope == ScopeChat && event.ChatID == 0:
		return ErrScopeChatID
	case !event.Source.Valid():
		return ErrInvalidSource
	}

	return nil
}

// List returns one page of events, newest first. Page forward by passing the
// ID of the last event as Filter.Before; an empty or short page is the end.
func (s *Service) List(ctx context.Context, filter Filter) ([]Event, error) {
	switch {
	case filter.Limit <= 0:
		filter.Limit = DefaultLimit
	case filter.Limit > MaxLimit:
		filter.Limit = MaxLimit
	}

	events, err := s.store.ListAuditEvents(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("list audit events: %w", err)
	}

	return events, nil
}

// Prune deletes events older than retentionDays before now and returns how
// many it removed. An event exactly retentionDays old is kept. Zero (or
// negative) retention keeps everything.
func (s *Service) Prune(ctx context.Context, now time.Time, retentionDays int) (int64, error) {
	if retentionDays <= 0 {
		return 0, nil
	}

	removed, err := s.store.PruneAuditEvents(ctx, now.UTC().Add(-time.Duration(retentionDays)*24*time.Hour))
	if err != nil {
		return 0, fmt.Errorf("prune audit events: %w", err)
	}

	return removed, nil
}

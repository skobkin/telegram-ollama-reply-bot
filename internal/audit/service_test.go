package audit

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeStore records what the service hands it.
type fakeStore struct {
	inserted []Event
	filter   Filter
	cutoff   time.Time
	err      error
	removed  int64
	pruned   bool
}

func (f *fakeStore) InsertAuditEvent(_ context.Context, event Event) (Event, error) {
	if f.err != nil {
		return Event{}, f.err
	}
	event.ID = int64(len(f.inserted) + 1)
	f.inserted = append(f.inserted, event)

	return event, nil
}

func (f *fakeStore) ListAuditEvents(_ context.Context, filter Filter) ([]Event, error) {
	f.filter = filter

	return f.inserted, f.err
}

func (f *fakeStore) PruneAuditEvents(_ context.Context, before time.Time) (int64, error) {
	f.pruned = true
	f.cutoff = before

	return f.removed, f.err
}

var fixedNow = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func newTestService(store Store) *Service {
	return NewService(store, func() time.Time { return fixedNow })
}

func validEvent() Event {
	return Event{ActorID: 7, Source: SourceWeb, Action: ActionSettingSet, Scope: ScopeGlobal, Target: "log_level", OldValue: "info", NewValue: "debug"}
}

func TestRecordFillsTimeAndSource(t *testing.T) {
	store := &fakeStore{}
	service := newTestService(store)

	event := validEvent()
	event.Source = ""
	if err := service.Record(WithSource(context.Background(), SourceTelegram), event); err != nil {
		t.Fatalf("record: %v", err)
	}

	got := store.inserted[0]
	if got.Source != SourceTelegram {
		t.Errorf("source = %q, want the one from the context", got.Source)
	}
	if !got.At.Equal(fixedNow) {
		t.Errorf("at = %v, want the clock's now", got.At)
	}
}

func TestRecordWithoutAnySourceRecordsUnknown(t *testing.T) {
	store := &fakeStore{}
	event := validEvent()
	event.Source = ""

	if err := newTestService(store).Record(context.Background(), event); err != nil {
		t.Fatalf("a missing source must not drop the record: %v", err)
	}
	if got := store.inserted[0].Source; got != SourceUnknown {
		t.Fatalf("source = %q, want %q", got, SourceUnknown)
	}
}

func TestRecordGuardsMultilineValues(t *testing.T) {
	store := &fakeStore{}
	old, updated := "be kind\nbe brief", "line\nbreak\nhere"
	event := validEvent()
	event.OldValue, event.NewValue = old, updated

	if err := newTestService(store).Record(context.Background(), event); err != nil {
		t.Fatalf("record: %v", err)
	}
	got := store.inserted[0]
	if got.OldValue != Summarize(old) || got.NewValue != Summarize(updated) {
		t.Fatalf("multiline values must be stored as fingerprints, got %q and %q", got.OldValue, got.NewValue)
	}
	for _, value := range []string{got.OldValue, got.NewValue} {
		if strings.Contains(value, "be kind") || strings.Contains(value, "break") {
			t.Fatalf("stored value %q contains input text", value)
		}
	}
}

func TestRecordGuardsValuesWithALoneCarriageReturn(t *testing.T) {
	store := &fakeStore{}
	old, updated := "be kind\rbe brief", "line\r\nbreak"
	event := validEvent()
	event.OldValue, event.NewValue = old, updated

	if err := newTestService(store).Record(context.Background(), event); err != nil {
		t.Fatalf("record: %v", err)
	}
	got := store.inserted[0]
	if got.OldValue != Summarize(old) || got.NewValue != Summarize(updated) {
		t.Fatalf("values with a carriage return must be stored as fingerprints, got %q and %q", got.OldValue, got.NewValue)
	}
}

func TestRecordKeepsExplicitSourceAndConvertsTimeToUTC(t *testing.T) {
	store := &fakeStore{}
	service := newTestService(store)

	event := validEvent()
	event.At = time.Date(2026, 12, 12, 13, 0, 0, 0, time.FixedZone("x", 3*3600))
	if err := service.Record(WithSource(context.Background(), SourceTelegram), event); err != nil {
		t.Fatalf("record: %v", err)
	}

	got := store.inserted[0]
	if got.Source != SourceWeb {
		t.Errorf("source = %q, want the explicit one", got.Source)
	}
	if got.At.Location() != time.UTC || !got.At.Equal(fixedNow) {
		t.Errorf("at = %v, want %v in UTC", got.At, fixedNow)
	}
}

func TestRecordRejectsMalformedEvents(t *testing.T) {
	cases := map[string]struct {
		mutate func(*Event)
		want   error
	}{
		"no action":         {func(e *Event) { e.Action = "" }, ErrNoAction},
		"unknown scope":     {func(e *Event) { e.Scope = "all" }, ErrInvalidScope},
		"global with chat":  {func(e *Event) { e.ChatID = -100 }, ErrScopeChatID},
		"chat without chat": {func(e *Event) { e.Scope = ScopeChat }, ErrScopeChatID},
		"unknown source":    {func(e *Event) { e.Source = "cli" }, ErrInvalidSource},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			store := &fakeStore{}
			event := validEvent()
			tc.mutate(&event)

			if err := newTestService(store).Record(context.Background(), event); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if len(store.inserted) != 0 {
				t.Fatal("a rejected event must not reach the store")
			}
		})
	}
}

func TestRecordTruncatesLongFields(t *testing.T) {
	store := &fakeStore{}
	event := validEvent()
	event.Target = strings.Repeat("t", 1000)
	event.OldValue = strings.Repeat("o", 1000)
	event.NewValue = strings.Repeat("n", 1000)
	event.Detail = strings.Repeat("d", 1000)

	if err := newTestService(store).Record(context.Background(), event); err != nil {
		t.Fatalf("record: %v", err)
	}
	got := store.inserted[0]
	for name, value := range map[string]string{"target": got.Target, "old": got.OldValue, "new": got.NewValue, "detail": got.Detail} {
		if n := len([]rune(value)); n != MaxValueRunes {
			t.Errorf("%s has %d runes, want %d", name, n, MaxValueRunes)
		}
	}
}

func TestRecordWrapsStoreErrors(t *testing.T) {
	boom := errors.New("disk full")
	err := newTestService(&fakeStore{err: boom}).Record(context.Background(), validEvent())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap the store error", err)
	}
}

func TestListAppliesPageSize(t *testing.T) {
	for limit, want := range map[int]int{0: DefaultLimit, -5: DefaultLimit, 10: 10, MaxLimit: MaxLimit, MaxLimit + 1: MaxLimit, 10000: MaxLimit} {
		store := &fakeStore{}
		if _, err := newTestService(store).List(context.Background(), Filter{Limit: limit, Action: ActionSettingSet}); err != nil {
			t.Fatalf("list: %v", err)
		}
		if store.filter.Limit != want || store.filter.Action != ActionSettingSet {
			t.Errorf("limit %d reached the store as %+v, want limit %d and the filter kept", limit, store.filter, want)
		}
	}
}

func TestPruneCutoffAndZeroRetention(t *testing.T) {
	store := &fakeStore{removed: 3}
	service := newTestService(store)

	removed, err := service.Prune(context.Background(), fixedNow, 30)
	if err != nil || removed != 3 {
		t.Fatalf("prune = %d, %v", removed, err)
	}
	if want := fixedNow.Add(-30 * 24 * time.Hour); !store.cutoff.Equal(want) {
		t.Fatalf("cutoff = %v, want %v", store.cutoff, want)
	}

	for _, days := range []int{0, -1} {
		store.pruned = false
		if removed, err := service.Prune(context.Background(), fixedNow, days); err != nil || removed != 0 || store.pruned {
			t.Fatalf("retention %d must keep everything without touching the store (removed %d, err %v)", days, removed, err)
		}
	}
}

func TestPruneWrapsStoreErrors(t *testing.T) {
	boom := errors.New("locked")
	if _, err := newTestService(&fakeStore{err: boom}).Prune(context.Background(), fixedNow, 1); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap the store error", err)
	}
}

func TestSourceContext(t *testing.T) {
	if source, ok := SourceFrom(context.Background()); ok || source != "" {
		t.Fatalf("an empty context has no source, got %q %v", source, ok)
	}
	ctx := WithSource(context.Background(), SourceWeb)
	if source, ok := SourceFrom(ctx); !ok || source != SourceWeb {
		t.Fatalf("source = %q %v, want web", source, ok)
	}
	if source, _ := SourceFrom(WithSource(ctx, SourceTelegram)); source != SourceTelegram {
		t.Fatalf("an inner source must win, got %q", source)
	}
}

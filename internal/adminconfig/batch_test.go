package adminconfig

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// batchStore records ApplySettingChanges calls on top of the shared stub.
type batchStore struct {
	*stubStore

	calls    int
	chatID   int64
	applied  []StoredChange
	actor    int64
	applyErr error
}

func (s *batchStore) ApplySettingChanges(_ context.Context, chatID int64, changes []StoredChange, actorID int64) error {
	s.calls++
	if s.applyErr != nil {
		return s.applyErr
	}
	s.chatID = chatID
	s.applied = changes
	s.actor = actorID

	return nil
}

func newBatchTestService(t *testing.T) (*Service, *batchStore) {
	t.Helper()

	store := &batchStore{stubStore: &stubStore{}}

	return NewService(store, nil, nil), store
}

func globalBefore(store *batchStore, field string) StoredValue {
	return StoredValue{Set: true, Value: GlobalFieldValue(store.global, field)}
}

func TestGlobalFieldValueReadsEveryGlobalField(t *testing.T) {
	t.Parallel()

	settings := GlobalSettings{CharacterName: "fox", ShowReplyPreviews: true, ChatModel: "m"}
	settings.Runtime = &RuntimeSettings{}
	*settings.Runtime = DefaultRuntimeSettings()
	if err := settings.Runtime.SetFieldValue("log_level", "debug"); err != nil {
		t.Fatalf("set runtime: %v", err)
	}

	for field, want := range map[string]string{
		"character_name":      "fox",
		"show_reply_previews": "true",
		"chat_model":          "m",
		"log_level":           "debug",
		"keep_tool_history":   "false",
	} {
		if got := GlobalFieldValue(settings, field); got != want {
			t.Errorf("GlobalFieldValue(%s) = %q, want %q", field, got, want)
		}
	}
	for _, spec := range GlobalFieldSpecs() {
		// Every spec must resolve without panicking, defaults included.
		_ = GlobalFieldValue(GlobalSettings{}, spec.Name)
	}
}

func TestApplyGlobalChangesStoresAllAndNotifiesOncePerFieldAfterCommit(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)
	type notified struct {
		field, value string
		actor        int64
		callsSeen    int
	}
	var got []notified
	svc.OnGlobalSettingChanged(func(_ context.Context, field, value string, actorID int64) {
		got = append(got, notified{field, value, actorID, store.calls})
	})
	store.global.ChatModel = "old-model"

	err := svc.ApplyGlobalChanges(context.Background(), []SettingChange{
		{Field: "log_level", Value: "debug", Before: globalBefore(store, "log_level")},
		{Field: "chat_model", Clear: true, Before: globalBefore(store, "chat_model")},
		{Field: "language", Value: "  English ", Before: globalBefore(store, "language")},
	}, 77)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}

	if store.calls != 1 || store.chatID != 0 || store.actor != 77 {
		t.Fatalf("store call: calls=%d chatID=%d actor=%d", store.calls, store.chatID, store.actor)
	}
	wantApplied := []StoredChange{
		{Field: "log_level", Value: "debug"},
		{Field: "chat_model", Clear: true},
		{Field: "language", Value: "English"},
	}
	if !reflect.DeepEqual(store.applied, wantApplied) {
		t.Fatalf("applied = %+v, want %+v", store.applied, wantApplied)
	}
	wantNotified := []notified{
		{"log_level", "debug", 77, 1},
		{"chat_model", "", 77, 1},
		{"language", "English", 77, 1},
	}
	if !reflect.DeepEqual(got, wantNotified) {
		t.Fatalf("notified = %+v, want %+v", got, wantNotified)
	}
}

func TestApplyGlobalChangesInvalidValueWritesNothing(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)
	notifications := 0
	svc.OnGlobalSettingChanged(func(context.Context, string, string, int64) { notifications++ })

	err := svc.ApplyGlobalChanges(context.Background(), []SettingChange{
		{Field: "language", Value: "English", Before: globalBefore(store, "language")},
		{Field: "log_level", Value: "verbose", Before: globalBefore(store, "log_level")},
	}, 1)

	var fieldErrs FieldErrors
	if !errors.As(err, &fieldErrs) {
		t.Fatalf("err = %v, want FieldErrors", err)
	}
	if len(fieldErrs) != 1 || fieldErrs["log_level"] == nil {
		t.Fatalf("FieldErrors = %v, want only log_level", fieldErrs)
	}
	if store.calls != 0 || notifications != 0 {
		t.Fatalf("store calls=%d notifications=%d, want none", store.calls, notifications)
	}
}

func TestApplyGlobalChangesRejectsClearOfNonClearableUnknownAndDuplicate(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)

	err := svc.ApplyGlobalChanges(context.Background(), []SettingChange{
		{Field: "log_level", Clear: true},
		{Field: "no_such_field", Value: "x"},
		{Field: "language", Value: "a"},
		{Field: "language", Value: "b"},
		{Field: "access_policy", Value: "allow_all"},
	}, 1)

	var fieldErrs FieldErrors
	if !errors.As(err, &fieldErrs) {
		t.Fatalf("err = %v, want FieldErrors", err)
	}
	for _, field := range []string{"log_level", "no_such_field", "language", "access_policy"} {
		if fieldErrs[field] == nil {
			t.Errorf("FieldErrors lacks %s: %v", field, fieldErrs)
		}
	}
	msg := err.Error()
	if strings.Index(msg, "access_policy") > strings.Index(msg, "language") ||
		strings.Index(msg, "language") > strings.Index(msg, "log_level") {
		t.Errorf("message must list fields sorted: %q", msg)
	}
	if store.calls != 0 {
		t.Fatalf("store called %d times", store.calls)
	}
}

func TestApplyGlobalChangesStaleBeforeRefusesAll(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)
	notifications := 0
	svc.OnGlobalSettingChanged(func(context.Context, string, string, int64) { notifications++ })
	store.global.Language = "German"

	err := svc.ApplyGlobalChanges(context.Background(), []SettingChange{
		{Field: "character_name", Value: "fox", Before: globalBefore(store, "character_name")},
		{Field: "language", Value: "English", Before: StoredValue{Set: true, Value: "French"}},
		{Field: "gender", Value: "female", Before: StoredValue{Set: true, Value: "other"}},
	}, 1)

	var stale *StaleFieldsError
	if !errors.As(err, &stale) {
		t.Fatalf("err = %v, want *StaleFieldsError", err)
	}
	if want := []string{"language", "gender"}; !reflect.DeepEqual(stale.Fields, want) {
		t.Fatalf("stale fields = %v, want %v", stale.Fields, want)
	}
	if store.calls != 0 || notifications != 0 {
		t.Fatalf("store calls=%d notifications=%d, want none", store.calls, notifications)
	}
}

func TestApplyGlobalChangesStoreFailureFiresNoHook(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)
	store.applyErr = errors.New("disk full")
	notifications := 0
	svc.OnGlobalSettingChanged(func(context.Context, string, string, int64) { notifications++ })

	err := svc.ApplyGlobalChanges(context.Background(), []SettingChange{
		{Field: "language", Value: "English", Before: globalBefore(store, "language")},
	}, 1)
	if !errors.Is(err, store.applyErr) {
		t.Fatalf("err = %v, want the store error", err)
	}
	if notifications != 0 {
		t.Fatalf("hook fired %d times after a failed write", notifications)
	}
}

func TestApplyChangesEmptyIsNoop(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)
	if err := svc.ApplyGlobalChanges(context.Background(), nil, 1); err != nil {
		t.Fatalf("global: %v", err)
	}
	if err := svc.ApplyChatChanges(context.Background(), 5, []SettingChange{}, 1); err != nil {
		t.Fatalf("chat: %v", err)
	}
	if store.calls != 0 {
		t.Fatalf("store called %d times", store.calls)
	}
}

func TestApplyChatChangesSetAndClearOverride(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)
	notifications := 0
	svc.OnGlobalSettingChanged(func(context.Context, string, string, int64) { notifications++ })
	store.chatFound = true
	store.chat = ChatSettings{ChatID: 5, ChatModel: "chat-m"}

	err := svc.ApplyChatChanges(context.Background(), 5, []SettingChange{
		{Field: "chat_model", Clear: true, Before: StoredValue{Set: true, Value: "chat-m"}},
		{Field: "web_search_enabled", Value: "yes", Before: StoredValue{}},
		{Field: "language", Value: "Dutch", Before: StoredValue{}},
	}, 9)
	if err == nil {
		t.Fatal(`"yes" is not a boolean; the batch must be refused`)
	}
	if store.calls != 0 {
		t.Fatalf("store called after a validation failure")
	}

	err = svc.ApplyChatChanges(context.Background(), 5, []SettingChange{
		{Field: "chat_model", Clear: true, Before: StoredValue{Set: true, Value: "chat-m"}},
		{Field: "web_search_enabled", Value: "TRUE", Before: StoredValue{}},
		{Field: "language", Value: "Dutch", Before: StoredValue{}},
	}, 9)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	want := []StoredChange{
		{Field: "chat_model", Clear: true},
		{Field: "web_search_enabled", Value: "true"},
		{Field: "language", Value: "Dutch"},
	}
	if store.calls != 1 || store.chatID != 5 || store.actor != 9 || !reflect.DeepEqual(store.applied, want) {
		t.Fatalf("calls=%d chatID=%d actor=%d applied=%+v", store.calls, store.chatID, store.actor, store.applied)
	}
	if notifications != 0 {
		t.Fatalf("chat changes must not fire the global hook, fired %d", notifications)
	}
}

func TestApplyChatChangesStaleOverride(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)
	store.chatFound = true
	store.chat = ChatSettings{ChatID: 5, ChatModel: "changed-elsewhere"}

	err := svc.ApplyChatChanges(context.Background(), 5, []SettingChange{
		// The page saw no override; one has appeared since.
		{Field: "chat_model", Value: "mine", Before: StoredValue{}},
		// The page saw no override and none exists.
		{Field: "language", Value: "Dutch", Before: StoredValue{}},
		// The page saw an override that no longer exists.
		{Field: "gender", Clear: true, Before: StoredValue{Set: true, Value: "f"}},
	}, 1)

	var stale *StaleFieldsError
	if !errors.As(err, &stale) {
		t.Fatalf("err = %v, want *StaleFieldsError", err)
	}
	if want := []string{"chat_model", "gender"}; !reflect.DeepEqual(stale.Fields, want) {
		t.Fatalf("stale fields = %v, want %v", stale.Fields, want)
	}
	if store.calls != 0 {
		t.Fatalf("store called %d times", store.calls)
	}
}

func TestApplyChatChangesChatWithoutRowHasNoOverrides(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)

	if err := svc.ApplyChatChanges(context.Background(), 5, []SettingChange{
		{Field: "language", Value: "Dutch", Before: StoredValue{}},
	}, 1); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if store.calls != 1 {
		t.Fatalf("store calls = %d, want 1", store.calls)
	}
}

func TestApplyChangesRejectGlobalOnlyFieldForChat(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)

	err := svc.ApplyChatChanges(context.Background(), 5, []SettingChange{
		{Field: "log_level", Value: "debug"},
	}, 1)

	var fieldErrs FieldErrors
	if !errors.As(err, &fieldErrs) || fieldErrs["log_level"] == nil {
		t.Fatalf("err = %v, want FieldErrors naming log_level", err)
	}
	if store.calls != 0 {
		t.Fatalf("store called %d times", store.calls)
	}
}

// gatedStore holds ApplySettingChanges until released and notes whether a
// single-field write reached the store while the batch was in flight.
type gatedStore struct {
	*stubStore

	entered       chan struct{}
	release       chan struct{}
	batchInFlight atomic.Bool
	overlapped    atomic.Bool
}

func (s *gatedStore) ApplySettingChanges(context.Context, int64, []StoredChange, int64) error {
	s.batchInFlight.Store(true)
	close(s.entered)
	<-s.release
	s.batchInFlight.Store(false)

	return nil
}

func (s *gatedStore) SetGlobalField(context.Context, string, string, int64) error {
	if s.batchInFlight.Load() {
		s.overlapped.Store(true)
	}

	return nil
}

func TestSingleFieldWritesWaitForARunningBatch(t *testing.T) {
	t.Parallel()

	store := &gatedStore{stubStore: &stubStore{}, entered: make(chan struct{}), release: make(chan struct{})}
	svc := NewService(store, nil, nil)

	batchDone := make(chan error, 1)
	go func() {
		batchDone <- svc.ApplyGlobalChanges(context.Background(), []SettingChange{
			{Field: "language", Value: "English", Before: StoredValue{Set: true}},
		}, 1)
	}()
	<-store.entered

	singleDone := make(chan error, 1)
	go func() { singleDone <- svc.SetGlobalSetting(context.Background(), "gender", "female", 2) }()

	select {
	case err := <-singleDone:
		t.Fatalf("single-field write finished while the batch was running: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(store.release)
	if err := <-batchDone; err != nil {
		t.Fatalf("batch: %v", err)
	}
	if err := <-singleDone; err != nil {
		t.Fatalf("single: %v", err)
	}
	if store.overlapped.Load() {
		t.Fatal("a single-field write reached the store during the batch")
	}
}

// The hook runs after the write lock is released, so it may write settings.
func TestBatchHookMayWriteSettings(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)
	svc.OnGlobalSettingChanged(func(ctx context.Context, field, _ string, actorID int64) {
		if field == "language" {
			_ = svc.SetGlobalSetting(ctx, "gender", "female", actorID)
		}
	})

	done := make(chan error, 1)
	go func() {
		done <- svc.ApplyGlobalChanges(context.Background(), []SettingChange{
			{Field: "language", Value: "English", Before: globalBefore(store, "language")},
		}, 1)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("apply: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("deadlock: the hook ran under the write lock")
	}
}

func TestApplyChatChangesRejectsChatIDZero(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)

	err := svc.ApplyChatChanges(context.Background(), 0, []SettingChange{
		{Field: "language", Value: "Dutch"},
	}, 1)
	if err == nil {
		t.Fatal("chat id 0 is the global scope and must be refused")
	}
	if store.calls != 0 {
		t.Fatalf("store called %d times", store.calls)
	}
	if err := svc.ApplyChatChanges(context.Background(), 0, nil, 1); err == nil {
		t.Fatal("chat id 0 must be refused even for an empty batch")
	}
}

func TestApplyGlobalChangesSkipsUnchangedValues(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)
	var notified []string
	svc.OnGlobalSettingChanged(func(_ context.Context, field, _ string, _ int64) {
		notified = append(notified, field)
	})
	store.global.Language = "English"
	level := GlobalFieldValue(store.global, "log_level")

	// Only no-ops: the store is not called and nothing is notified.
	err := svc.ApplyGlobalChanges(context.Background(), []SettingChange{
		{Field: "language", Value: " English ", Before: globalBefore(store, "language")},
		{Field: "log_level", Value: level, Before: globalBefore(store, "log_level")},
		{Field: "chat_model", Clear: true, Before: globalBefore(store, "chat_model")},
	}, 1)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if store.calls != 0 || len(notified) != 0 {
		t.Fatalf("store calls=%d notified=%v, want none", store.calls, notified)
	}

	// Mixed: only the real change is written and notified.
	err = svc.ApplyGlobalChanges(context.Background(), []SettingChange{
		{Field: "language", Value: "English", Before: globalBefore(store, "language")},
		{Field: "gender", Value: "female", Before: globalBefore(store, "gender")},
	}, 1)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if want := []StoredChange{{Field: "gender", Value: "female"}}; !reflect.DeepEqual(store.applied, want) {
		t.Fatalf("applied = %+v, want %+v", store.applied, want)
	}
	if !reflect.DeepEqual(notified, []string{"gender"}) {
		t.Fatalf("notified = %v, want [gender]", notified)
	}
}

func TestApplyGlobalChangesStillChecksStalenessOfUnchangedValues(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)
	store.global.Language = "English"

	err := svc.ApplyGlobalChanges(context.Background(), []SettingChange{
		{Field: "language", Value: "English", Before: StoredValue{Value: "French"}},
	}, 1)

	var stale *StaleFieldsError
	if !errors.As(err, &stale) || !reflect.DeepEqual(stale.Fields, []string{"language"}) {
		t.Fatalf("err = %v, want stale language", err)
	}
}

func TestApplyChatChangesSkipsUnchangedOverrides(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)
	store.chatFound = true
	store.chat = ChatSettings{ChatID: 5, ChatModel: "chat-m"}

	err := svc.ApplyChatChanges(context.Background(), 5, []SettingChange{
		{Field: "chat_model", Value: "chat-m", Before: StoredValue{Set: true, Value: "chat-m"}},
		{Field: "language", Clear: true, Before: StoredValue{}},
	}, 1)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if store.calls != 0 {
		t.Fatalf("store called %d times for a batch of no-ops", store.calls)
	}

	err = svc.ApplyChatChanges(context.Background(), 5, []SettingChange{
		{Field: "chat_model", Value: "chat-m", Before: StoredValue{Set: true, Value: "chat-m"}},
		{Field: "language", Value: "Dutch", Before: StoredValue{}},
	}, 1)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if want := []StoredChange{{Field: "language", Value: "Dutch"}}; !reflect.DeepEqual(store.applied, want) {
		t.Fatalf("applied = %+v, want %+v", store.applied, want)
	}
}

// Before.Set only means something for chat overrides; a global field always
// has a value, so a caller that leaves it false is not stale.
func TestApplyGlobalChangesIgnoresBeforeSet(t *testing.T) {
	t.Parallel()

	svc, store := newBatchTestService(t)
	store.global.Language = "German"

	err := svc.ApplyGlobalChanges(context.Background(), []SettingChange{
		{Field: "language", Value: "English", Before: StoredValue{Value: "German"}},
	}, 1)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if store.calls != 1 {
		t.Fatalf("store calls = %d, want 1", store.calls)
	}
}

package adminconfig

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestResolvedScheduledTasksSwitchFollowsTheChatOverride(t *testing.T) {
	t.Parallel()

	on, off := true, false
	store := &stubStore{}
	svc := NewService(store, nil, nil)
	resolve := func(global bool, chat *bool) bool {
		t.Helper()
		store.global = GlobalSettings{ScheduledTasksEnabled: global}
		store.chat, store.chatFound = ChatSettings{ScheduledTasksEnabled: chat}, chat != nil
		resolved, err := svc.ResolveChatConfig(context.Background(), 42)
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}

		return resolved.ScheduledTasksEnabled
	}

	if resolve(false, nil) || !resolve(true, nil) {
		t.Fatal("a chat without an override inherits the global switch")
	}
	if !resolve(false, &on) {
		t.Fatal("a chat can turn tasks on while they are off globally")
	}
	if resolve(true, &off) {
		t.Fatal("a chat can turn tasks off while they are on globally")
	}
}

func TestScheduledTaskRuntimeSettingsDefaultsAndBounds(t *testing.T) {
	t.Parallel()

	defaults := DefaultRuntimeSettings()
	if defaults.ScheduledTasksMaxPerChat != 5 || defaults.ScheduledTasksPauseAfterFailures != 3 || defaults.ScheduledTaskTimeout != 0 {
		t.Fatalf("defaults = %d/%d/%v, want 5/3/0", defaults.ScheduledTasksMaxPerChat, defaults.ScheduledTasksPauseAfterFailures, defaults.ScheduledTaskTimeout)
	}

	valid := map[string]string{
		"scheduled_tasks_max_per_chat":         "50",
		"scheduled_tasks_pause_after_failures": "0",
		"scheduled_task_timeout":               "30m",
	}
	settings := defaults
	for name, value := range valid {
		if err := settings.SetFieldValue(name, value); err != nil {
			t.Fatalf("set %s=%q: %v", name, value, err)
		}
		if got, _ := settings.FieldValue(name); got != value {
			t.Fatalf("%s round-trips as %q, want %q", name, got, value)
		}
	}
	if settings.ScheduledTasksMaxPerChat != 50 || settings.ScheduledTasksPauseAfterFailures != 0 || settings.ScheduledTaskTimeout != 30*time.Minute {
		t.Fatalf("typed values not applied: %+v", settings)
	}

	for name, value := range map[string]string{
		"scheduled_tasks_max_per_chat":         "0",
		"scheduled_tasks_pause_after_failures": "101",
		"scheduled_task_timeout":               "31m",
	} {
		if err := settings.SetFieldValue(name, value); err == nil {
			t.Fatalf("%s accepted %q", name, value)
		}
	}
	if err := settings.SetFieldValue("scheduled_tasks_max_per_chat", "51"); err == nil {
		t.Fatal("more than 50 tasks per chat must be rejected")
	}

	spec, ok := RuntimeFieldSpec("scheduled_task_timeout")
	if !ok || spec.ZeroLabel != "Same as processing timeout" {
		t.Fatalf("the zero timeout must read as the processing timeout, got %+v", spec)
	}
}

// The switch is offered in both scopes and with the other task settings in one
// section, and the backup resets it to off on a fresh installation.
func TestScheduledTasksSettingsAreCataloguedInBothScopes(t *testing.T) {
	t.Parallel()

	section, ok := SectionByCode("ts")
	if !ok || section.Parent != "tl" {
		t.Fatalf("the scheduled tasks section must sit under Tools: %+v", section)
	}
	wantGlobal := []string{"scheduled_tasks_enabled", "scheduled_tasks_max_per_chat", "scheduled_tasks_pause_after_failures", "scheduled_task_timeout"}
	if !slices.Equal(section.Global, wantGlobal) || !slices.Equal(section.Chat, []string{"scheduled_tasks_enabled"}) {
		t.Fatalf("section fields = %v / %v", section.Global, section.Chat)
	}

	var global, chat FieldSpec
	for _, spec := range GlobalFieldSpecs() {
		if spec.Name == "scheduled_tasks_enabled" {
			global = spec
		}
	}
	for _, spec := range ChatFieldSpecs() {
		if spec.Name == "scheduled_tasks_enabled" {
			chat = spec
		}
	}
	if global.Kind != KindBool || chat.Kind != KindBoolTriState {
		t.Fatalf("kinds = %v / %v, want bool / tri-state", global.Kind, chat.Kind)
	}
	if GlobalFieldDefault(global) != "false" {
		t.Fatalf("fresh default = %q, want false", GlobalFieldDefault(global))
	}
}

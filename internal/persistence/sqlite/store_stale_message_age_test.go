package sqlite

import (
	"context"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func TestStoreStaleMessageAgeRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	global, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get global settings: %v", err)
	}
	if global.StaleMessageAge != adminconfig.DefaultStaleMessageAge {
		t.Fatalf("fresh store stale message age = %q, want 10m", global.StaleMessageAge)
	}

	for _, age := range adminconfig.StaleMessageAges() {
		if err := store.SetGlobalField(ctx, "stale_message_age", string(age), 42); err != nil {
			t.Fatalf("set stale_message_age %q: %v", age, err)
		}
		global, err = store.GetGlobalSettings(ctx)
		if err != nil {
			t.Fatalf("get global settings: %v", err)
		}
		if global.StaleMessageAge != age {
			t.Fatalf("stale message age = %q, want %q", global.StaleMessageAge, age)
		}
	}

	if err := store.SetGlobalField(ctx, "stale_message_age", "30m", 42); err != nil {
		t.Fatalf("set stale_message_age: %v", err)
	}
	for _, invalid := range []string{"", "inherit", "on", "10M", "1m"} {
		if err := store.SetGlobalField(ctx, "stale_message_age", invalid, 42); err == nil {
			t.Fatalf("stale_message_age accepted %q", invalid)
		}
	}
	global, err = store.GetGlobalSettings(ctx)
	if err != nil || global.StaleMessageAge != "30m" {
		t.Fatalf("rejected writes must leave the value: %q, %v", global.StaleMessageAge, err)
	}

	// The setting is global only: a chat write must be rejected.
	if err := store.SetChatField(ctx, 123, "stale_message_age", "5m", 42); err == nil {
		t.Fatal("chat stale_message_age must be rejected")
	}
}

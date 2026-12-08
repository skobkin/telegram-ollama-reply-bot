package sqlite

import (
	"context"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func TestStoreURLFetchPolicyRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	global, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get global settings: %v", err)
	}
	if global.URLFetchPolicy != adminconfig.URLFetchKnownOnly {
		t.Fatalf("fresh store url fetch policy = %q, want known_only", global.URLFetchPolicy)
	}

	if err := store.SetGlobalField(ctx, "url_fetch_policy", "unrestricted", 42); err != nil {
		t.Fatalf("set global url_fetch_policy: %v", err)
	}
	global, err = store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get updated global settings: %v", err)
	}
	if global.URLFetchPolicy != adminconfig.URLFetchUnrestricted {
		t.Fatalf("global url fetch policy = %q, want unrestricted", global.URLFetchPolicy)
	}
	for _, invalid := range []string{"", "inherit", "on"} {
		if err := store.SetGlobalField(ctx, "url_fetch_policy", invalid, 42); err == nil {
			t.Fatalf("global url_fetch_policy accepted %q", invalid)
		}
		if err := store.SetChatField(ctx, 123, "url_fetch_policy", invalid, 42); err == nil {
			t.Fatalf("chat url_fetch_policy accepted %q", invalid)
		}
	}

	chatPolicy := func() adminconfig.URLFetchPolicy {
		t.Helper()
		chat, ok, err := store.GetChatSettings(ctx, 123)
		if err != nil || !ok {
			t.Fatalf("get chat settings: ok=%v err=%v", ok, err)
		}

		return chat.URLFetchPolicy
	}

	if err := store.SetChatField(ctx, 123, "url_fetch_policy", "off", 42); err != nil {
		t.Fatalf("set chat url_fetch_policy: %v", err)
	}
	if err := store.SetChatField(ctx, 123, "language", "English", 42); err != nil {
		t.Fatalf("set chat language: %v", err)
	}
	if got := chatPolicy(); got != adminconfig.URLFetchOff {
		t.Fatalf("chat override = %q, want off after an unrelated write", got)
	}

	if err := store.ClearChatField(ctx, 123, "url_fetch_policy", 42); err != nil {
		t.Fatalf("clear chat url_fetch_policy: %v", err)
	}
	if got := chatPolicy(); got != "" {
		t.Fatalf("cleared override = %q, want inherit", got)
	}
}

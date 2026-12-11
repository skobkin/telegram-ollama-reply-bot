package sqlite

import (
	"context"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// changedRuntimeValue returns a valid value different from the default.
func changedRuntimeValue(t *testing.T, spec adminconfig.FieldSpec) string {
	t.Helper()

	switch spec.Name {
	case "search_providers":
		return "kagi,tavily"
	case "content_extractors":
		return "domdistiller,readability"
	case "fetch_user_agent":
		return "TestAgent/1.0"
	}
	if spec.Kind == adminconfig.KindEnum {
		for _, option := range spec.Enum {
			if option.Value != spec.Default {
				return option.Value
			}
		}
	}
	for _, preset := range spec.Presets {
		if preset != spec.Default {
			return preset
		}
	}
	t.Fatalf("no changed value for %s", spec.Name)

	return ""
}

func TestGlobalRuntimeSettingsDefaultAfterMigration(t *testing.T) {
	store := openTestStore(t)

	settings, err := store.GetGlobalSettings(context.Background())
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if settings.Runtime == nil || !settings.Runtime.Equal(adminconfig.DefaultRuntimeSettings()) {
		t.Fatalf("fresh store must hold the default runtime settings, got %+v", settings.Runtime)
	}
	if !settings.ImageRecognitionEnabled {
		t.Fatalf("image recognition must default to on")
	}
}

func TestGlobalRuntimeSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	want := adminconfig.DefaultRuntimeSettings()
	for _, spec := range adminconfig.RuntimeFieldSpecs() {
		value := changedRuntimeValue(t, spec)
		if err := store.SetGlobalField(ctx, spec.Name, value, 42); err != nil {
			t.Fatalf("set %s=%q: %v", spec.Name, value, err)
		}
		if err := want.SetFieldValue(spec.Name, value); err != nil {
			t.Fatalf("expected value %s=%q: %v", spec.Name, value, err)
		}
	}

	settings, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	for _, spec := range adminconfig.RuntimeFieldSpecs() {
		got, _ := settings.Runtime.FieldValue(spec.Name)
		expected, _ := want.FieldValue(spec.Name)
		if got != expected {
			t.Fatalf("%s: stored %q, want %q", spec.Name, got, expected)
		}
	}
}

func TestGlobalRuntimeSettingsRejectInvalidValues(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	for field, value := range map[string]string{
		"processing_timeout":       "1s",
		"tool_loop_max_iterations": "0",
		"search_providers":         "bing",
		"content_extractors":       "",
		"log_level":                "verbose",
		"fetch_user_agent":         "bad\nagent",
	} {
		if err := store.SetGlobalField(ctx, field, value, 42); err == nil {
			t.Fatalf("%s=%q must be rejected", field, value)
		}
	}
}

func TestImageRecognitionSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	if err := store.SetGlobalField(ctx, "image_recognition_enabled", "false", 42); err != nil {
		t.Fatalf("set global: %v", err)
	}
	global, err := store.GetGlobalSettings(ctx)
	if err != nil || global.ImageRecognitionEnabled {
		t.Fatalf("global switch not stored: %+v err %v", global.ImageRecognitionEnabled, err)
	}

	if err := store.SetChatField(ctx, 123, "image_recognition_enabled", "true", 42); err != nil {
		t.Fatalf("set chat: %v", err)
	}
	chat, _, err := store.GetChatSettings(ctx, 123)
	if err != nil || chat.ImageRecognitionEnabled == nil || !*chat.ImageRecognitionEnabled {
		t.Fatalf("chat override not stored: %v err %v", chat.ImageRecognitionEnabled, err)
	}

	if err := store.ClearChatField(ctx, 123, "image_recognition_enabled", 42); err != nil {
		t.Fatalf("clear: %v", err)
	}
	chat, _, _ = store.GetChatSettings(ctx, 123)
	if chat.ImageRecognitionEnabled != nil {
		t.Fatalf("cleared override must inherit, got %v", *chat.ImageRecognitionEnabled)
	}

	if err := store.SetChatField(ctx, 123, "image_recognition_enabled", "false", 42); err != nil {
		t.Fatalf("set chat again: %v", err)
	}
	if err := store.ClearChatField(ctx, 123, adminconfig.ClearAllExceptInstructions, 42); err != nil {
		t.Fatalf("reset: %v", err)
	}
	chat, _, _ = store.GetChatSettings(ctx, 123)
	if chat.ImageRecognitionEnabled != nil {
		t.Fatalf("the settings reset must clear the image recognition override")
	}
}

func TestDescribeImagesBeforeDecidingRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	global, err := store.GetGlobalSettings(ctx)
	if err != nil || global.DescribeImagesBeforeDeciding {
		t.Fatalf("the global switch must default to off: %v err %v", global.DescribeImagesBeforeDeciding, err)
	}
	if err := store.SetGlobalField(ctx, "describe_images_before_deciding", "true", 42); err != nil {
		t.Fatalf("set global: %v", err)
	}
	global, err = store.GetGlobalSettings(ctx)
	if err != nil || !global.DescribeImagesBeforeDeciding {
		t.Fatalf("global switch not stored: %v err %v", global.DescribeImagesBeforeDeciding, err)
	}
	if err := store.SetGlobalField(ctx, "describe_images_before_deciding", "maybe", 42); err == nil {
		t.Fatal("a non-boolean value must be rejected")
	}

	if err := store.SetChatField(ctx, 123, "describe_images_before_deciding", "false", 42); err != nil {
		t.Fatalf("set chat: %v", err)
	}
	chat, _, err := store.GetChatSettings(ctx, 123)
	if err != nil || chat.DescribeImagesBeforeDeciding == nil || *chat.DescribeImagesBeforeDeciding {
		t.Fatalf("chat override not stored: %v err %v", chat.DescribeImagesBeforeDeciding, err)
	}

	if err := store.ClearChatField(ctx, 123, "describe_images_before_deciding", 42); err != nil {
		t.Fatalf("clear: %v", err)
	}
	chat, _, _ = store.GetChatSettings(ctx, 123)
	if chat.DescribeImagesBeforeDeciding != nil {
		t.Fatalf("cleared override must inherit, got %v", *chat.DescribeImagesBeforeDeciding)
	}

	if err := store.SetChatField(ctx, 123, "describe_images_before_deciding", "true", 42); err != nil {
		t.Fatalf("set chat again: %v", err)
	}
	if err := store.ClearChatField(ctx, 123, adminconfig.ClearAllExceptInstructions, 42); err != nil {
		t.Fatalf("reset: %v", err)
	}
	chat, _, _ = store.GetChatSettings(ctx, 123)
	if chat.DescribeImagesBeforeDeciding != nil {
		t.Fatal("the settings reset must clear the override")
	}
}

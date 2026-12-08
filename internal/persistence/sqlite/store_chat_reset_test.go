package sqlite

import (
	"context"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// The reset that keeps prompts must clear every other chat field, including
// fields added later: the test sets all of them from the specs.
func TestClearAllExceptInstructions(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	for _, chatID := range []int64{123, 456} {
		for _, spec := range adminconfig.ChatFieldSpecs() {
			value := "text"
			switch spec.Kind {
			case adminconfig.KindEnum:
				value = spec.Enum[len(spec.Enum)-1].Value
			case adminconfig.KindBool, adminconfig.KindBoolTriState:
				value = "true"
			case adminconfig.KindString:
			}
			if err := store.SetChatField(ctx, chatID, spec.Name, value, 42); err != nil {
				t.Fatalf("set %s: %v", spec.Name, err)
			}
		}
	}

	if err := store.ClearChatField(ctx, 123, adminconfig.ClearAllExceptInstructions, 7); err != nil {
		t.Fatalf("clear: %v", err)
	}

	svc := adminconfig.NewService(store, nil, nil)
	for chatID, reset := range map[int64]bool{123: true, 456: false} {
		view, err := svc.EffectiveChatConfig(ctx, chatID)
		if err != nil {
			t.Fatalf("view: %v", err)
		}
		for _, field := range view.Fields {
			want := !reset || field.Spec.Name == "decision_instructions"
			if field.Overridden != want {
				t.Errorf("chat %d %s: overridden = %v, want %v", chatID, field.Spec.Name, field.Overridden, want)
			}
		}
	}

	// A chat without a settings row has nothing to clear.
	if err := store.ClearChatField(ctx, 789, adminconfig.ClearAllExceptInstructions, 7); err != nil {
		t.Fatalf("clear without a row: %v", err)
	}
	if _, found, err := store.GetChatSettings(ctx, 789); err != nil || found {
		t.Fatalf("no row may appear: found=%v err=%v", found, err)
	}
}

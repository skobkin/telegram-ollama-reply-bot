package sqlite

import (
	"context"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func TestApplySettingChangesGlobalWritesEverythingInOneBatch(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	if err := store.SetGlobalField(ctx, "chat_model", "old", 1); err != nil {
		t.Fatalf("seed: %v", err)
	}

	err := store.ApplySettingChanges(ctx, 0, []adminconfig.StoredChange{
		{Field: "character_name", Value: "foxbot"},
		{Field: "show_reply_previews", Value: "true"},
		{Field: "log_level", Value: "debug"},
		{Field: "chat_model", Clear: true},
	}, 42)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}

	got, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.CharacterName != "foxbot" || !got.ShowReplyPreviews || got.ChatModel != "" {
		t.Fatalf("unexpected global settings: %+v", got)
	}
	if level, _ := got.Runtime.FieldValue("log_level"); level != "debug" {
		t.Fatalf("log_level = %q, want debug", level)
	}
	if got.UpdatedBy != 42 {
		t.Fatalf("updated_by = %d, want 42", got.UpdatedBy)
	}
}

func TestApplySettingChangesGlobalFailureRollsBackEverything(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	before, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	for name, bad := range map[string]adminconfig.StoredChange{
		"unknown field":  {Field: "no_such_column", Value: "x"},
		"invalid value":  {Field: "default_interactivity_mode", Value: "chaotic"},
		"runtime reject": {Field: "log_level", Value: "verbose"},
	} {
		err := store.ApplySettingChanges(ctx, 0, []adminconfig.StoredChange{
			{Field: "character_name", Value: "first"},
			bad,
			{Field: "language", Value: "last"},
		}, 42)
		if err == nil {
			t.Fatalf("%s: want an error", name)
		}

		after, getErr := store.GetGlobalSettings(ctx)
		if getErr != nil {
			t.Fatalf("%s: get: %v", name, getErr)
		}
		if after.CharacterName != before.CharacterName || after.Language != before.Language ||
			after.UpdatedBy != before.UpdatedBy || !after.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatalf("%s: row changed despite the failed batch: %+v", name, after)
		}
	}
}

func TestApplySettingChangesChatSetsAndClearsOverrides(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	if err := store.SetChatField(ctx, 123, "chat_model", "chat-m", 1); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := store.SetChatField(ctx, 123, "gender", "female", 1); err != nil {
		t.Fatalf("seed: %v", err)
	}

	err := store.ApplySettingChanges(ctx, 123, []adminconfig.StoredChange{
		{Field: "chat_model", Clear: true},
		{Field: "language", Value: "Dutch"},
		{Field: "web_search_enabled", Value: "true"},
	}, 42)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}

	chat, found, err := store.GetChatSettings(ctx, 123)
	if err != nil || !found {
		t.Fatalf("get: found=%v err=%v", found, err)
	}
	if chat.ChatModel != "" || chat.Language != "Dutch" || chat.Gender != "female" ||
		chat.WebSearchEnabled == nil || !*chat.WebSearchEnabled || chat.UpdatedBy != 42 {
		t.Fatalf("unexpected chat settings: %+v", chat)
	}
}

func TestApplySettingChangesChatWithoutRowCreatesItOnlyForSets(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	if err := store.ApplySettingChanges(ctx, 7, []adminconfig.StoredChange{{Field: "language", Clear: true}}, 42); err != nil {
		t.Fatalf("clear only: %v", err)
	}
	if _, found, _ := store.GetChatSettings(ctx, 7); found {
		t.Fatal("clearing an override of a chat without settings must not create a row")
	}

	if err := store.ApplySettingChanges(ctx, 7, []adminconfig.StoredChange{{Field: "language", Value: "Dutch"}}, 42); err != nil {
		t.Fatalf("set: %v", err)
	}
	chat, found, err := store.GetChatSettings(ctx, 7)
	if err != nil || !found || chat.Language != "Dutch" {
		t.Fatalf("found=%v err=%v chat=%+v", found, err, chat)
	}
}

func TestApplySettingChangesChatFailureRollsBackRowCreation(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	if err := store.SetChatField(ctx, 123, "gender", "female", 1); err != nil {
		t.Fatalf("seed: %v", err)
	}

	err := store.ApplySettingChanges(ctx, 123, []adminconfig.StoredChange{
		{Field: "gender", Clear: true},
		{Field: "language", Value: "Dutch"},
		{Field: "no_such_column", Value: "x"},
	}, 42)
	if err == nil {
		t.Fatal("want an error")
	}
	chat, _, getErr := store.GetChatSettings(ctx, 123)
	if getErr != nil {
		t.Fatalf("get: %v", getErr)
	}
	if chat.Gender != "female" || chat.Language != "" || chat.UpdatedBy != 1 {
		t.Fatalf("row changed despite the failed batch: %+v", chat)
	}

	// A failed batch for a chat with no row must not leave one behind.
	if err := store.ApplySettingChanges(ctx, 9, []adminconfig.StoredChange{
		{Field: "language", Value: "Dutch"},
		{Field: "no_such_column", Value: "x"},
	}, 42); err == nil {
		t.Fatal("want an error")
	}
	if _, found, _ := store.GetChatSettings(ctx, 9); found {
		t.Fatal("a failed batch left a chat row behind")
	}
}

func TestApplySettingChangesEmptyBatchIsNoop(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	if err := store.ApplySettingChanges(ctx, 0, nil, 42); err != nil {
		t.Fatalf("global: %v", err)
	}
	if err := store.ApplySettingChanges(ctx, 5, nil, 42); err != nil {
		t.Fatalf("chat: %v", err)
	}
	if _, found, _ := store.GetChatSettings(ctx, 5); found {
		t.Fatal("an empty batch must not create a chat row")
	}
}

// A clear never reads the change's Value, even if a caller left one in.
func TestApplySettingChangesGlobalClearIgnoresValue(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	if err := store.SetGlobalField(ctx, "chat_model", "old", 1); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := store.ApplySettingChanges(ctx, 0, []adminconfig.StoredChange{
		{Field: "chat_model", Clear: true, Value: "leftover"},
	}, 42); err != nil {
		t.Fatalf("apply: %v", err)
	}

	got, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.ChatModel != "" {
		t.Fatalf("chat_model = %q, want cleared", got.ChatModel)
	}
}

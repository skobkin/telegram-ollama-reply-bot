package sqlite

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()

	store, err := Open(context.Background(), filepath.Join(t.TempDir(), "bot.sqlite"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	return store
}

func TestOpenConfiguresSingleSQLiteConnection(t *testing.T) {
	store := openTestStore(t)

	stats := store.db.Stats()
	if stats.MaxOpenConnections != 1 {
		t.Fatalf("expected single sqlite connection, got max open connections %d", stats.MaxOpenConnections)
	}

	var foreignKeys int
	if err := store.db.QueryRowContext(context.Background(), `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		t.Fatalf("read foreign_keys pragma: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("expected foreign_keys pragma enabled, got %d", foreignKeys)
	}

	var busyTimeout int
	if err := store.db.QueryRowContext(context.Background(), `PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
		t.Fatalf("read busy_timeout pragma: %v", err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("expected busy_timeout pragma 5000, got %d", busyTimeout)
	}
}

func TestStoreConcurrentChatCatalogUpserts(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	const workers = 32
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- store.UpsertChatCatalog(ctx, adminconfig.ChatCatalogEntry{
				ChatID:      int64(100 + i%4),
				ChatType:    "supergroup",
				Title:       "Test chat",
				DisplayName: "Test chat",
			})
		}(i)
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent upsert chat catalog: %v", err)
		}
	}

	chats, err := store.ListChats(ctx)
	if err != nil {
		t.Fatalf("list chats: %v", err)
	}
	if len(chats) != 4 {
		t.Fatalf("expected 4 catalog entries, got %d: %+v", len(chats), chats)
	}
}

func TestStoreGlobalFieldsAndPromptOverrides(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	global, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get global settings: %v", err)
	}
	if global.DefaultInteractivityMode != adminconfig.InteractivityDisabled {
		t.Fatalf("expected disabled default interactivity, got %q", global.DefaultInteractivityMode)
	}

	if err := store.SetGlobalField(ctx, "character_name", "foxbot", 42); err != nil {
		t.Fatalf("set global field: %v", err)
	}
	global, err = store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get updated global settings: %v", err)
	}
	if global.CharacterName != "foxbot" {
		t.Fatalf("unexpected character_name: %q", global.CharacterName)
	}

	if err := store.SetPromptTemplate(ctx, adminconfig.PromptFeatureChat, 123, "chat {{.CharacterName}}", 42); err != nil {
		t.Fatalf("set prompt template: %v", err)
	}
	body, ok, err := store.GetPromptTemplate(ctx, adminconfig.PromptFeatureChat, 123)
	if err != nil {
		t.Fatalf("get prompt template: %v", err)
	}
	if !ok || body != "chat {{.CharacterName}}" {
		t.Fatalf("unexpected chat prompt override: ok=%v body=%q", ok, body)
	}
}

func TestStoreChatLanguageAndGenderOverrides(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	if err := store.SetChatField(ctx, 123, "character_name", "kitsune", 42); err != nil {
		t.Fatalf("set chat character_name: %v", err)
	}
	if err := store.SetChatField(ctx, 123, "language", "English", 42); err != nil {
		t.Fatalf("set chat language: %v", err)
	}
	if err := store.SetChatField(ctx, 123, "gender", "female", 42); err != nil {
		t.Fatalf("set chat gender: %v", err)
	}

	chat, ok, err := store.GetChatSettings(ctx, 123)
	if err != nil {
		t.Fatalf("get chat settings: %v", err)
	}
	if !ok {
		t.Fatalf("expected chat settings to exist")
	}
	if chat.CharacterName != "kitsune" || chat.Language != "English" || chat.Gender != "female" {
		t.Fatalf("unexpected chat persona overrides: %+v", chat)
	}

	if err := store.ClearChatField(ctx, 123, "character_name", 42); err != nil {
		t.Fatalf("clear chat character_name: %v", err)
	}
	if err := store.ClearChatField(ctx, 123, "language", 42); err != nil {
		t.Fatalf("clear chat language: %v", err)
	}
	if err := store.ClearChatField(ctx, 123, "gender", 42); err != nil {
		t.Fatalf("clear chat gender: %v", err)
	}

	chat, ok, err = store.GetChatSettings(ctx, 123)
	if err != nil {
		t.Fatalf("get cleared chat settings: %v", err)
	}
	if !ok {
		t.Fatalf("expected chat settings to remain")
	}
	if chat.CharacterName != "" || chat.Language != "" || chat.Gender != "" {
		t.Fatalf("expected cleared persona overrides, got %+v", chat)
	}
}

// TestStoreAutoSummaryEnabledRoundTrip covers the tri-state chat toggle and
// the global default: set keeps the value, clear restores NULL (inherit),
// and the global default round-trips through SetGlobalField.
func TestStoreAutoSummaryEnabledRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	global, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get global settings: %v", err)
	}
	if global.DefaultAutoSummaryEnabled {
		t.Fatalf("expected feature off on a fresh store")
	}

	if err := store.SetGlobalField(ctx, "default_auto_summary_enabled", "true", 42); err != nil {
		t.Fatalf("set global default_auto_summary_enabled: %v", err)
	}
	global, err = store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get updated global settings: %v", err)
	}
	if !global.DefaultAutoSummaryEnabled {
		t.Fatalf("expected global default to flip on")
	}

	if err := store.SetChatField(ctx, 123, "auto_summary_enabled", "false", 42); err != nil {
		t.Fatalf("set chat auto_summary_enabled: %v", err)
	}
	chat, ok, err := store.GetChatSettings(ctx, 123)
	if err != nil || !ok {
		t.Fatalf("get chat settings: ok=%v err=%v", ok, err)
	}
	if chat.AutoSummaryEnabled == nil || *chat.AutoSummaryEnabled {
		t.Fatalf("expected explicit false override, got %+v", chat.AutoSummaryEnabled)
	}

	if err := store.ClearChatField(ctx, 123, "auto_summary_enabled", 42); err != nil {
		t.Fatalf("clear chat auto_summary_enabled: %v", err)
	}
	chat, ok, err = store.GetChatSettings(ctx, 123)
	if err != nil || !ok {
		t.Fatalf("get cleared chat settings: ok=%v err=%v", ok, err)
	}
	if chat.AutoSummaryEnabled != nil {
		t.Fatalf("expected NULL (inherit) after clear, got %+v", chat.AutoSummaryEnabled)
	}

	// Setting another field afterwards must keep auto_summary_enabled NULL
	// (bootstrap INSERT must not touch it).
	if err := store.SetChatField(ctx, 123, "language", "English", 42); err != nil {
		t.Fatalf("set chat language: %v", err)
	}
	chat, ok, err = store.GetChatSettings(ctx, 123)
	if err != nil || !ok {
		t.Fatalf("get chat settings after language set: ok=%v err=%v", ok, err)
	}
	if chat.AutoSummaryEnabled != nil {
		t.Fatalf("expected auto_summary_enabled to stay NULL after unrelated field set, got %+v", chat.AutoSummaryEnabled)
	}
}

// TestStoreClearAllChatOverridesDeletesRow pins the atomic reset-all: the
// ClearChatField "all" operation is a single DELETE, so the whole override
// row disappears. A per-field loop would leave a NULLed row behind — a
// failed reset between writes could then land half-way.
func TestStoreClearAllChatOverridesDeletesRow(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	for field, value := range map[string]string{
		"character_name": "kitsune",
		"language":       "English",
	} {
		if err := store.SetChatField(ctx, 123, field, value, 42); err != nil {
			t.Fatalf("set chat %s: %v", field, err)
		}
	}

	if err := store.ClearChatField(ctx, 123, "all", 42); err != nil {
		t.Fatalf("clear all overrides: %v", err)
	}

	_, found, err := store.GetChatSettings(ctx, 123)
	if err != nil {
		t.Fatalf("get chat settings after reset: %v", err)
	}
	if found {
		t.Fatalf("reset-all must delete the whole override row, not NULL it field by field")
	}
}

func TestStoreChatCatalogAndWhitelist(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	if err := store.UpsertChatCatalog(ctx, adminconfig.ChatCatalogEntry{
		ChatID:      100,
		ChatType:    "supergroup",
		Title:       "Test chat",
		DisplayName: "Test chat",
	}); err != nil {
		t.Fatalf("upsert chat catalog: %v", err)
	}

	chats, err := store.ListChats(ctx)
	if err != nil {
		t.Fatalf("list chats: %v", err)
	}
	if len(chats) != 1 || chats[0].ChatID != 100 {
		t.Fatalf("unexpected chats: %+v", chats)
	}

	if err := store.AddWhitelistChat(ctx, 100, 42); err != nil {
		t.Fatalf("add whitelist chat: %v", err)
	}
	ok, err := store.IsChatWhitelisted(ctx, 100)
	if err != nil {
		t.Fatalf("check whitelist: %v", err)
	}
	if !ok {
		t.Fatalf("expected chat to be whitelisted")
	}
}

func TestStoreReminderLifecycle(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	createdAt := time.Date(2026, 4, 20, 10, 0, 0, 0, time.UTC)
	reminder := reminders.Reminder{
		ID:            "rem_123",
		Scope:         state.ConversationScope{ChatID: 100, TopicID: 55},
		CreatorUserID: 42,
		Text:          "pay lessons",
		Schedule: reminders.Schedule{
			Type:             reminders.ScheduleTypeMonthly,
			Timezone:         "Europe/Moscow",
			DayOfMonth:       20,
			TimeOfDayMinutes: 19 * 60,
		},
		NextDueAt: createdAt.Add(9 * time.Hour),
		State:     reminders.StateActive,
		CreatedAt: createdAt,
		UpdatedAt: createdAt,
	}
	if err := store.CreateReminder(ctx, reminder); err != nil {
		t.Fatalf("create reminder: %v", err)
	}

	items, err := store.ListReminders(ctx, reminders.ListFilter{ChatID: 100})
	if err != nil {
		t.Fatalf("list reminders: %v", err)
	}
	if len(items) != 1 || items[0].ID != reminder.ID || items[0].Scope.TopicID != 55 {
		t.Fatalf("unexpected reminders: %+v", items)
	}

	fetched, ok, err := store.GetReminder(ctx, reminder.ID)
	if err != nil {
		t.Fatalf("get reminder: %v", err)
	}
	if !ok || fetched.Schedule.Type != reminders.ScheduleTypeMonthly {
		t.Fatalf("unexpected reminder fetch: ok=%v reminder=%+v", ok, fetched)
	}

	deliveredAt := createdAt.Add(10 * time.Hour)
	nextDue := createdAt.AddDate(0, 1, 0)
	if err := store.UpdateReminderDelivery(ctx, reminder.ID, deliveredAt, nextDue, reminders.StateActive); err != nil {
		t.Fatalf("update reminder delivery: %v", err)
	}

	fetched, ok, err = store.GetReminder(ctx, reminder.ID)
	if err != nil {
		t.Fatalf("get updated reminder: %v", err)
	}
	if !ok || !fetched.LastDeliveredAt.Equal(deliveredAt) || !fetched.NextDueAt.Equal(nextDue) {
		t.Fatalf("unexpected updated reminder: %+v", fetched)
	}

	if err := store.CancelReminder(ctx, reminder.ID); err != nil {
		t.Fatalf("cancel reminder: %v", err)
	}
	items, err = store.ListReminders(ctx, reminders.ListFilter{ChatID: 100})
	if err != nil {
		t.Fatalf("list reminders after cancel: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("expected no active reminders, got %+v", items)
	}
}

// TestStorePreviewSettingsRoundTrip covers the preview settings: the global
// master switch/default mode/tool-history retention round-trip through
// SetGlobalField, and the per-chat preview mode override (set, clear back to
// inherit) plus tri-state keep-tool-history behave like the other
// inheritable fields.
func TestStorePreviewSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	global, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get global settings: %v", err)
	}
	if global.ShowReplyPreviews {
		t.Fatalf("expected previews off on a fresh store")
	}
	if global.DefaultPreviewMode != adminconfig.PreviewModeTools {
		t.Fatalf("expected default preview mode tools on a fresh store, got %q", global.DefaultPreviewMode)
	}
	if !global.KeepToolHistory {
		t.Fatalf("expected keep tool history on by default on a fresh store")
	}

	if err := store.SetGlobalField(ctx, "show_reply_previews", "true", 42); err != nil {
		t.Fatalf("set show_reply_previews: %v", err)
	}
	if err := store.SetGlobalField(ctx, "default_preview_mode", "all_tools", 42); err != nil {
		t.Fatalf("set default_preview_mode: %v", err)
	}
	global, err = store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get updated global settings: %v", err)
	}
	if !global.ShowReplyPreviews || global.DefaultPreviewMode != adminconfig.PreviewModeAllTools || !global.KeepToolHistory {
		t.Fatalf("unexpected global preview settings: %+v", global)
	}

	if err := store.SetChatField(ctx, 123, "preview_mode", "tools", 42); err != nil {
		t.Fatalf("set chat preview_mode: %v", err)
	}
	chat, ok, err := store.GetChatSettings(ctx, 123)
	if err != nil || !ok {
		t.Fatalf("get chat settings: ok=%v err=%v", ok, err)
	}
	if !chat.HasPreviewMode || chat.PreviewMode != adminconfig.PreviewModeTools {
		t.Fatalf("expected explicit tools override, got has=%v mode=%q", chat.HasPreviewMode, chat.PreviewMode)
	}

	if err := store.SetChatField(ctx, 123, "keep_tool_history", "false", 42); err != nil {
		t.Fatalf("set chat keep_tool_history: %v", err)
	}
	chat, ok, err = store.GetChatSettings(ctx, 123)
	if err != nil || !ok {
		t.Fatalf("get chat settings after keep_tool_history set: ok=%v err=%v", ok, err)
	}
	if chat.KeepToolHistory == nil || *chat.KeepToolHistory {
		t.Fatalf("expected explicit false keep_tool_history, got %+v", chat.KeepToolHistory)
	}

	if err := store.ClearChatField(ctx, 123, "preview_mode", 42); err != nil {
		t.Fatalf("clear chat preview_mode: %v", err)
	}
	if err := store.ClearChatField(ctx, 123, "keep_tool_history", 42); err != nil {
		t.Fatalf("clear chat keep_tool_history: %v", err)
	}
	chat, ok, err = store.GetChatSettings(ctx, 123)
	if err != nil || !ok {
		t.Fatalf("get cleared chat settings: ok=%v err=%v", ok, err)
	}
	if chat.HasPreviewMode || chat.PreviewMode != "" {
		t.Fatalf("expected inherit preview_mode after clear, got has=%v mode=%q", chat.HasPreviewMode, chat.PreviewMode)
	}
	if chat.KeepToolHistory != nil {
		t.Fatalf("expected NULL (inherit) keep_tool_history after clear, got %+v", chat.KeepToolHistory)
	}

	// Setting an unrelated field afterwards must keep the preview overrides
	// cleared (bootstrap INSERT must not touch them).
	if err := store.SetChatField(ctx, 123, "language", "English", 42); err != nil {
		t.Fatalf("set chat language: %v", err)
	}
	chat, ok, err = store.GetChatSettings(ctx, 123)
	if err != nil || !ok {
		t.Fatalf("get chat settings after language set: ok=%v err=%v", ok, err)
	}
	if chat.HasPreviewMode || chat.KeepToolHistory != nil {
		t.Fatalf("preview overrides must stay cleared after unrelated field set: %+v", chat)
	}

	if err := store.SetGlobalField(ctx, "default_preview_mode", "off", 42); err == nil {
		t.Fatal("global default_preview_mode must reject off (master switch governs)")
	}
	if err := store.SetChatField(ctx, 123, "preview_mode", "bogus", 42); err == nil {
		t.Fatal("chat preview_mode must reject unsupported values")
	}
}

// TestStoreWebSearchSettingsRoundTrip covers the web search permission: the
// global default is on for a fresh store, the per-chat tri-state is stored as
// NULL (inherit) / 1 / 0, and unrelated writes and "reset overrides" leave it
// in the expected state.
func TestStoreWebSearchSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	global, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get global settings: %v", err)
	}
	if !global.WebSearchEnabled {
		t.Fatal("expected web search on by default on a fresh store")
	}

	if err := store.SetGlobalField(ctx, "web_search_enabled", "false", 42); err != nil {
		t.Fatalf("set global web_search_enabled: %v", err)
	}
	global, err = store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get updated global settings: %v", err)
	}
	if global.WebSearchEnabled {
		t.Fatal("expected global web search off after update")
	}
	if err := store.SetGlobalField(ctx, "web_search_enabled", "maybe", 42); err == nil {
		t.Fatal("global web_search_enabled must reject non-boolean values")
	}

	if err := store.SetChatField(ctx, 123, "web_search_enabled", "true", 42); err != nil {
		t.Fatalf("set chat web_search_enabled: %v", err)
	}
	chat, ok, err := store.GetChatSettings(ctx, 123)
	if err != nil || !ok {
		t.Fatalf("get chat settings: ok=%v err=%v", ok, err)
	}
	if chat.WebSearchEnabled == nil || !*chat.WebSearchEnabled {
		t.Fatalf("expected explicit true override, got %+v", chat.WebSearchEnabled)
	}

	if err := store.SetChatField(ctx, 123, "web_search_enabled", "false", 42); err != nil {
		t.Fatalf("set chat web_search_enabled false: %v", err)
	}
	chat, _, err = store.GetChatSettings(ctx, 123)
	if err != nil {
		t.Fatalf("get chat settings: %v", err)
	}
	if chat.WebSearchEnabled == nil || *chat.WebSearchEnabled {
		t.Fatalf("expected explicit false override, got %+v", chat.WebSearchEnabled)
	}

	// An unrelated write must not disturb the override.
	if err := store.SetChatField(ctx, 123, "language", "English", 42); err != nil {
		t.Fatalf("set chat language: %v", err)
	}
	chat, _, err = store.GetChatSettings(ctx, 123)
	if err != nil {
		t.Fatalf("get chat settings: %v", err)
	}
	if chat.WebSearchEnabled == nil || *chat.WebSearchEnabled {
		t.Fatalf("override must survive unrelated writes, got %+v", chat.WebSearchEnabled)
	}

	if err := store.ClearChatField(ctx, 123, "web_search_enabled", 42); err != nil {
		t.Fatalf("clear chat web_search_enabled: %v", err)
	}
	chat, _, err = store.GetChatSettings(ctx, 123)
	if err != nil {
		t.Fatalf("get cleared chat settings: %v", err)
	}
	if chat.WebSearchEnabled != nil {
		t.Fatalf("expected NULL (inherit) after clear, got %+v", chat.WebSearchEnabled)
	}

	// Enabling a chat override on a fresh chat row and then resetting all
	// overrides returns the chat to inheritance.
	if err := store.SetChatField(ctx, 456, "web_search_enabled", "true", 42); err != nil {
		t.Fatalf("set second chat web_search_enabled: %v", err)
	}
	if err := store.ClearChatField(ctx, 456, "all", 42); err != nil {
		t.Fatalf("reset second chat overrides: %v", err)
	}
	if _, ok, err := store.GetChatSettings(ctx, 456); err != nil || ok {
		t.Fatalf("expected reset chat to have no settings row, ok=%v err=%v", ok, err)
	}
}

// TestStoreImageGenerationSettingsRoundTrip covers the image generation
// settings: the global permission defaults on and the model defaults empty on
// a fresh store, the per-chat tri-state is stored as NULL (inherit) / 1 / 0,
// the model is a global-only clearable string, and unrelated writes and
// "reset overrides" leave things in the expected state.
func TestStoreImageGenerationSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	global, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get global settings: %v", err)
	}
	if !global.ImageGenerationEnabled {
		t.Fatal("expected image generation on by default on a fresh store")
	}
	if global.ImageGenerationModel != "" {
		t.Fatalf("expected an empty image generation model on a fresh store, got %q", global.ImageGenerationModel)
	}

	if err := store.SetGlobalField(ctx, "image_generation_enabled", "false", 42); err != nil {
		t.Fatalf("set global image_generation_enabled: %v", err)
	}
	if err := store.SetGlobalField(ctx, "image_generation_model", "MiniMax-H3-Image", 42); err != nil {
		t.Fatalf("set global image_generation_model: %v", err)
	}
	global, err = store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get updated global settings: %v", err)
	}
	if global.ImageGenerationEnabled || global.ImageGenerationModel != "MiniMax-H3-Image" {
		t.Fatalf("unexpected global image generation settings: enabled=%v model=%q", global.ImageGenerationEnabled, global.ImageGenerationModel)
	}
	if err := store.SetGlobalField(ctx, "image_generation_enabled", "maybe", 42); err == nil {
		t.Fatal("global image_generation_enabled must reject non-boolean values")
	}

	// Clearing the model is an explicit empty write.
	if err := store.SetGlobalField(ctx, "image_generation_model", "", 42); err != nil {
		t.Fatalf("clear global image_generation_model: %v", err)
	}
	global, _ = store.GetGlobalSettings(ctx)
	if global.ImageGenerationModel != "" {
		t.Fatalf("expected the model to be cleared, got %q", global.ImageGenerationModel)
	}

	// The model has no per-chat variant.
	if err := store.SetChatField(ctx, 123, "image_generation_model", "x", 42); err == nil {
		t.Fatal("image_generation_model must not be settable per chat")
	}

	if err := store.SetChatField(ctx, 123, "image_generation_enabled", "true", 42); err != nil {
		t.Fatalf("set chat image_generation_enabled: %v", err)
	}
	chat, ok, err := store.GetChatSettings(ctx, 123)
	if err != nil || !ok {
		t.Fatalf("get chat settings: ok=%v err=%v", ok, err)
	}
	if chat.ImageGenerationEnabled == nil || !*chat.ImageGenerationEnabled {
		t.Fatalf("expected explicit true override, got %+v", chat.ImageGenerationEnabled)
	}

	if err := store.SetChatField(ctx, 123, "image_generation_enabled", "false", 42); err != nil {
		t.Fatalf("set chat image_generation_enabled false: %v", err)
	}
	if err := store.SetChatField(ctx, 123, "language", "English", 42); err != nil {
		t.Fatalf("set chat language: %v", err)
	}
	chat, _, err = store.GetChatSettings(ctx, 123)
	if err != nil {
		t.Fatalf("get chat settings: %v", err)
	}
	if chat.ImageGenerationEnabled == nil || *chat.ImageGenerationEnabled {
		t.Fatalf("override must survive unrelated writes as false, got %+v", chat.ImageGenerationEnabled)
	}

	if err := store.ClearChatField(ctx, 123, "image_generation_enabled", 42); err != nil {
		t.Fatalf("clear chat image_generation_enabled: %v", err)
	}
	chat, _, err = store.GetChatSettings(ctx, 123)
	if err != nil {
		t.Fatalf("get cleared chat settings: %v", err)
	}
	if chat.ImageGenerationEnabled != nil {
		t.Fatalf("expected NULL (inherit) after clear, got %+v", chat.ImageGenerationEnabled)
	}

	if err := store.SetChatField(ctx, 456, "image_generation_enabled", "true", 42); err != nil {
		t.Fatalf("set second chat image_generation_enabled: %v", err)
	}
	if err := store.ClearChatField(ctx, 456, "all", 42); err != nil {
		t.Fatalf("reset second chat overrides: %v", err)
	}
	if _, ok, err := store.GetChatSettings(ctx, 456); err != nil || ok {
		t.Fatalf("expected reset chat to have no settings row, ok=%v err=%v", ok, err)
	}
}

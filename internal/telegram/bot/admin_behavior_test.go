package bot

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/config"
	adminui "telegram-ollama-reply-bot/internal/telegram/adminui"

	tg "github.com/mymmrac/telego"
)

type adminStoreStub struct {
	adminconfig.GlobalSettings
	chatSettings adminconfig.ChatSettings
	chatFound    bool
	// chats is the chat catalog ListChats serves.
	chats []adminconfig.ChatCatalogEntry
	// promptTemplates serves settable per-feature prompt template bodies;
	// a missing feature falls through to the caller's default exactly like
	// the hardcoded empty store it replaces.
	promptTemplates map[adminconfig.PromptFeature]string
	// writes counts settings/prompt writes, so isolation tests can prove an
	// admin input was actually consumed and applied.
	writes atomic.Int32
}

func (s *adminStoreStub) GetGlobalSettings(context.Context) (adminconfig.GlobalSettings, error) {
	return s.GlobalSettings, nil
}
func (s *adminStoreStub) SetGlobalField(context.Context, string, string, int64) error {
	s.writes.Add(1)

	return nil
}
func (s *adminStoreStub) ApplySettingChanges(context.Context, int64, []adminconfig.StoredChange, int64) error {
	s.writes.Add(1)

	return nil
}
func (s *adminStoreStub) GetChatSettings(context.Context, int64) (adminconfig.ChatSettings, bool, error) {
	return s.chatSettings, s.chatFound, nil
}
func (s *adminStoreStub) SetChatField(context.Context, int64, string, string, int64) error {
	return nil
}
func (s *adminStoreStub) ClearChatField(context.Context, int64, string, int64) error { return nil }
func (s *adminStoreStub) GetPromptTemplate(_ context.Context, feature adminconfig.PromptFeature, _ int64) (string, bool, error) {
	body, ok := s.promptTemplates[feature]

	return body, ok, nil
}
func (s *adminStoreStub) SetPromptTemplate(context.Context, adminconfig.PromptFeature, int64, string, int64) error {
	s.writes.Add(1)

	return nil
}
func (s *adminStoreStub) ClearPromptTemplate(context.Context, adminconfig.PromptFeature, int64) error {
	return nil
}
func (s *adminStoreStub) UpsertChatCatalog(context.Context, adminconfig.ChatCatalogEntry) error {
	return nil
}
func (s *adminStoreStub) ListChats(context.Context) ([]adminconfig.ChatCatalogEntry, error) {
	return s.chats, nil
}
func (s *adminStoreStub) AddWhitelistChat(context.Context, int64, int64) error   { return nil }
func (s *adminStoreStub) RemoveWhitelistChat(context.Context, int64) error       { return nil }
func (s *adminStoreStub) ListWhitelistChats(context.Context) ([]int64, error)    { return nil, nil }
func (s *adminStoreStub) IsChatWhitelisted(context.Context, int64) (bool, error) { return false, nil }
func (s *adminStoreStub) GetAccessPolicy(context.Context) (adminconfig.AccessPolicy, error) {
	return adminconfig.AccessPolicyAllowlist, nil
}
func (s *adminStoreStub) SetAccessPolicy(context.Context, adminconfig.AccessPolicy, int64) error {
	return nil
}
func (s *adminStoreStub) ListWhitelistEntries(context.Context) ([]adminconfig.WhitelistEntry, error) {
	return nil, nil
}

func TestShouldProcessChatMessageDisabledByDefault(t *testing.T) {
	b := &Bot{
		cfg: config.BotConfig{AdminIDs: []int64{1}},
		admin: adminconfig.NewService(&adminStoreStub{
			GlobalSettings: adminconfig.GlobalSettings{
				CharacterName:            "bot",
				Language:                 "Russian",
				Gender:                   "neutral",
				DefaultInteractivityMode: adminconfig.InteractivityDisabled,
			},
		}, nil, nil),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	message := tg.Message{
		Text: "hello bot",
		Chat: tg.Chat{ID: 100, Type: tg.ChatTypeSupergroup},
		From: &tg.User{ID: 2},
	}

	resolved, ok := b.resolveChatConfig(context.Background(), message)
	if !ok {
		t.Fatalf("expected chat config to resolve")
	}
	if b.shouldProcessChatMessage(resolved, message) {
		t.Fatalf("expected disabled interactivity to block processing")
	}
}

// TestResolveChatConfigWithoutAdminUsesDefaultRuntime pins the limits of a
// bot wired without an admin service: the same defaults runtimeSettings
// returns, not zero values (no processing deadline, one tool round).
func TestResolveChatConfigWithoutAdminUsesDefaultRuntime(t *testing.T) {
	t.Parallel()

	b := &Bot{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}

	resolved, ok := b.resolveChatConfig(context.Background(), tg.Message{Chat: tg.Chat{ID: 100}})
	if !ok {
		t.Fatalf("expected chat config to resolve without an admin service")
	}

	want := b.runtimeSettings(context.Background())
	if resolved.Runtime.ProcessingTimeout != want.ProcessingTimeout || resolved.Runtime.ProcessingTimeout <= 0 {
		t.Fatalf("processing timeout: want the default %v, got %v", want.ProcessingTimeout, resolved.Runtime.ProcessingTimeout)
	}
	if resolved.Runtime.ToolLoopMaxIterations != want.ToolLoopMaxIterations {
		t.Fatalf("tool rounds: want the default %d, got %d", want.ToolLoopMaxIterations, resolved.Runtime.ToolLoopMaxIterations)
	}
}

func TestAdminControlsDisabledTextIncludesUserID(t *testing.T) {
	t.Parallel()

	text := adminui.AdminControlsDisabledText(&tg.User{ID: 123456789})
	expected := "Admin controls are disabled: BOT__ADMIN_IDS is empty.\nYour Telegram user ID: 123456789\nSet BOT__ADMIN_IDS=123456789"

	if text != expected {
		t.Fatalf("unexpected text: expected %q, got %q", expected, text)
	}
}

func TestAdminControlsDisabledTextWithoutUser(t *testing.T) {
	t.Parallel()

	text := adminui.AdminControlsDisabledText(nil)
	expected := "Admin controls are disabled: BOT__ADMIN_IDS is empty."

	if text != expected {
		t.Fatalf("unexpected text: expected %q, got %q", expected, text)
	}
}

func TestFormatConfigFieldsIncludesInteractivityModes(t *testing.T) {
	t.Parallel()

	text := formatConfigFields([]string{"language", "interactivity_mode"})
	expected := "language\ninteractivity_mode (disabled, mentions_only, mentions_or_replies)"

	if text != expected {
		t.Fatalf("unexpected text: expected %q, got %q", expected, text)
	}
}

// The settings backup is not exercised through this stub.
func (s *adminStoreStub) ListChatSettings(context.Context) ([]adminconfig.ChatSettings, error) {
	return nil, nil
}
func (s *adminStoreStub) ListPromptTemplates(context.Context) ([]adminconfig.PromptTemplate, error) {
	return nil, nil
}
func (s *adminStoreStub) ReplaceConfiguration(context.Context, adminconfig.ConfigurationReplacement, int64) error {
	return nil
}

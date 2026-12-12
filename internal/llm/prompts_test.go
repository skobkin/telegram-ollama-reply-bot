package llm

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

type promptStoreStub struct {
	global    adminconfig.GlobalSettings
	chat      adminconfig.ChatSettings
	chatFound bool
	prompts   map[string]string
}

func (s *promptStoreStub) GetGlobalSettings(context.Context) (adminconfig.GlobalSettings, error) {
	return s.global, nil
}
func (s *promptStoreStub) SetGlobalField(context.Context, string, string, int64) error { return nil }
func (s *promptStoreStub) ApplySettingChanges(context.Context, int64, []adminconfig.StoredChange, int64) error {
	return nil
}
func (s *promptStoreStub) GetChatSettings(context.Context, int64) (adminconfig.ChatSettings, bool, error) {
	return s.chat, s.chatFound, nil
}
func (s *promptStoreStub) SetChatField(context.Context, int64, string, string, int64) error {
	return nil
}
func (s *promptStoreStub) ClearChatField(context.Context, int64, string, int64) error { return nil }
func (s *promptStoreStub) GetPromptTemplate(_ context.Context, feature adminconfig.PromptFeature, chatID int64) (string, bool, error) {
	body, ok := s.prompts[fmt.Sprintf("%s:%d", feature, chatID)]

	return body, ok, nil
}
func (s *promptStoreStub) SetPromptTemplate(context.Context, adminconfig.PromptFeature, int64, string, int64) error {
	return nil
}
func (s *promptStoreStub) ClearPromptTemplate(context.Context, adminconfig.PromptFeature, int64) error {
	return nil
}
func (s *promptStoreStub) UpsertChatCatalog(context.Context, adminconfig.ChatCatalogEntry) error {
	return nil
}
func (s *promptStoreStub) ListChats(context.Context) ([]adminconfig.ChatCatalogEntry, error) {
	return nil, nil
}
func (s *promptStoreStub) AddWhitelistChat(context.Context, int64, int64) error   { return nil }
func (s *promptStoreStub) RemoveWhitelistChat(context.Context, int64) error       { return nil }
func (s *promptStoreStub) ListWhitelistChats(context.Context) ([]int64, error)    { return nil, nil }
func (s *promptStoreStub) IsChatWhitelisted(context.Context, int64) (bool, error) { return false, nil }
func (s *promptStoreStub) GetAccessPolicy(context.Context) (adminconfig.AccessPolicy, error) {
	return adminconfig.AccessPolicyAllowlist, nil
}
func (s *promptStoreStub) SetAccessPolicy(context.Context, adminconfig.AccessPolicy, int64) error {
	return nil
}
func (s *promptStoreStub) ListWhitelistEntries(context.Context) ([]adminconfig.WhitelistEntry, error) {
	return nil, nil
}

func TestAdminPromptRendererUsesPerChatLanguageAndGender(t *testing.T) {
	svc := adminconfig.NewService(&promptStoreStub{
		global: adminconfig.GlobalSettings{
			CharacterName:            "bot",
			Language:                 "Russian",
			Gender:                   "neutral",
			DefaultInteractivityMode: adminconfig.InteractivityDisabled,
		},
		chatFound: true,
		chat: adminconfig.ChatSettings{
			CharacterName: "kitsune",
			Language:      "English",
			Gender:        "female",
		},
		prompts: map[string]string{
			"chat:5": "name={{.CharacterName}} lang={{.Language}} gender={{.Gender}} model={{.Model}}",
		},
	}, nil, nil)

	renderer := NewAdminPromptRenderer(svc, "kitsune_bot")
	rendered, err := renderer.RenderChatSystemPrompt(context.Background(), PromptScope{ChatID: 5}, "gemma", "", "policy")
	if err != nil {
		t.Fatalf("render chat prompt: %v", err)
	}

	if !strings.Contains(rendered, "name=kitsune") || !strings.Contains(rendered, "lang=English") || !strings.Contains(rendered, "gender=female") {
		t.Fatalf("unexpected rendered prompt: %q", rendered)
	}
}

func TestAdminPromptRendererRendersBotUsername(t *testing.T) {
	svc := adminconfig.NewService(&promptStoreStub{
		global: adminconfig.GlobalSettings{
			CharacterName:            "bot",
			Language:                 "Russian",
			Gender:                   "neutral",
			DefaultInteractivityMode: adminconfig.InteractivityDisabled,
		},
		prompts: map[string]string{
			"chat:0": "handle=@{{.BotUsername}}",
		},
	}, nil, nil)

	rendered, err := NewAdminPromptRenderer(svc, "kitsune_bot").RenderChatSystemPrompt(context.Background(), PromptScope{}, "gemma", "", "")
	if err != nil {
		t.Fatalf("render chat prompt: %v", err)
	}
	if !strings.Contains(rendered, "handle=@kitsune_bot") {
		t.Fatalf("expected bot username in prompt, got %q", rendered)
	}

	empty, err := NewAdminPromptRenderer(svc, "").RenderChatSystemPrompt(context.Background(), PromptScope{}, "gemma", "", "")
	if err != nil {
		t.Fatalf("render chat prompt without username: %v", err)
	}
	if !strings.Contains(empty, "handle=@") {
		t.Fatalf("expected bare @ when username unset, got %q", empty)
	}
}

func TestDefaultChatPromptTemplateBotUsernameClause(t *testing.T) {
	svc := adminconfig.NewService(&promptStoreStub{
		global: adminconfig.GlobalSettings{
			CharacterName:            "bot",
			Language:                 "Russian",
			Gender:                   "neutral",
			DefaultInteractivityMode: adminconfig.InteractivityDisabled,
		},
	}, nil, nil)

	rendered, err := NewAdminPromptRenderer(svc, "kitsune_bot").RenderChatSystemPrompt(context.Background(), PromptScope{}, "gemma", "", "")
	if err != nil {
		t.Fatalf("render default chat prompt: %v", err)
	}
	if !strings.Contains(rendered, "Твой username в Telegram: @kitsune_bot.") {
		t.Fatalf("expected bot username clause in default prompt, got %q", rendered)
	}

	rendered, err = NewAdminPromptRenderer(svc, "").RenderChatSystemPrompt(context.Background(), PromptScope{}, "gemma", "", "")
	if err != nil {
		t.Fatalf("render default chat prompt without username: %v", err)
	}
	if strings.Contains(rendered, "Твой username в Telegram") {
		t.Fatalf("expected no bot username clause when unset, got %q", rendered)
	}
}

func TestAdminPromptRendererRendersToolPolicyInChatPrompt(t *testing.T) {
	svc := adminconfig.NewService(&promptStoreStub{
		global: adminconfig.GlobalSettings{
			CharacterName:            "bot",
			Language:                 "Russian",
			Gender:                   "neutral",
			DefaultInteractivityMode: adminconfig.InteractivityDisabled,
		},
		prompts: map[string]string{
			"chat:0": "policy={{.ToolPolicy}} lang={{.Language}} model={{.Model}}",
		},
	}, nil, nil)

	renderer := NewAdminPromptRenderer(svc, "")
	rendered, err := renderer.RenderChatSystemPrompt(context.Background(), PromptScope{}, "gemma", "ctx", "line one")
	if err != nil {
		t.Fatalf("render chat prompt: %v", err)
	}

	if !strings.Contains(rendered, "policy=line one") || !strings.Contains(rendered, "lang=Russian") || !strings.Contains(rendered, "model=gemma") {
		t.Fatalf("unexpected rendered prompt: %q", rendered)
	}
}

// TestAdminPromptRendererCapturedPersona pins the operation-snapshot
// rendering contract: a captured template body is executed with the
// captured settings and never re-resolved from the store, so a store
// mutation cannot split the persona mid-operation; an empty body falls back
// to the ordinary live resolution, and ChatPromptBody exposes the same body
// the snapshot captures.
func TestAdminPromptRendererCapturedPersona(t *testing.T) {
	store := &promptStoreStub{
		global: adminconfig.GlobalSettings{
			CharacterName:            "bot",
			Language:                 "Russian",
			Gender:                   "neutral",
			DefaultInteractivityMode: adminconfig.InteractivityDisabled,
		},
		prompts: map[string]string{
			"chat:5": "LIVE name={{.CharacterName}} lang={{.Language}}",
		},
	}
	renderer := NewAdminPromptRenderer(adminconfig.NewService(store, nil, nil), "")

	captured, err := renderer.RenderCapturedChatSystemPrompt(context.Background(), CapturedPersona{
		TemplateBody:  "CAPTURED name={{.CharacterName}} lang={{.Language}} model={{.Model}} policy={{.ToolPolicy}}",
		Language:      "English",
		Gender:        "female",
		CharacterName: "Ada",
	}, 5, "gemma", "hint", "no tools")
	if err != nil {
		t.Fatalf("render captured persona: %v", err)
	}
	if !strings.Contains(captured, "CAPTURED name=Ada lang=English model=gemma policy=no tools") {
		t.Fatalf("captured body must render with the snapshot settings, got %q", captured)
	}
	if strings.Contains(captured, "LIVE") {
		t.Fatalf("captured body must not re-resolve the live template, got %q", captured)
	}

	// A store change after the capture is invisible to the captured path.
	store.prompts["chat:5"] = "MUTATED name={{.CharacterName}}"
	again, err := renderer.RenderCapturedChatSystemPrompt(context.Background(), CapturedPersona{
		TemplateBody:  "CAPTURED name={{.CharacterName}}",
		Language:      "English",
		CharacterName: "Ada",
	}, 5, "gemma", "", "")
	if err != nil {
		t.Fatalf("render captured persona after store change: %v", err)
	}
	if !strings.Contains(again, "CAPTURED name=Ada") || strings.Contains(again, "MUTATED") {
		t.Fatalf("store mutation must not affect a captured body, got %q", again)
	}

	// Without a captured body the ordinary live resolution applies.
	live, err := renderer.RenderCapturedChatSystemPrompt(context.Background(), CapturedPersona{
		Language:      "English",
		CharacterName: "Ada",
	}, 5, "gemma", "", "")
	if err != nil {
		t.Fatalf("render live persona: %v", err)
	}
	if !strings.Contains(live, "MUTATED name=Ada") {
		t.Fatalf("empty captured body must fall back to the live template, got %q", live)
	}

	// ChatPromptBody resolves the same live body the fallback renders.
	body, err := renderer.ChatPromptBody(context.Background(), 5)
	if err != nil {
		t.Fatalf("chat prompt body: %v", err)
	}
	if body != "MUTATED name={{.CharacterName}}" {
		t.Fatalf("chat prompt body must be the live template body, got %q", body)
	}
}

// The image recognition clause follows the operation: a captured persona
// carries its snapshot's switch, a fresh render the chat's effective one
// (off while the selected recognizer is unavailable).
func TestChatPromptFollowsTheEffectiveImageRecognition(t *testing.T) {
	store := &promptStoreStub{
		global: adminconfig.GlobalSettings{
			CharacterName:            "bot",
			Language:                 "Russian",
			DefaultInteractivityMode: adminconfig.InteractivityDisabled,
			ImageRecognitionEnabled:  true,
		},
		prompts: map[string]string{"chat:0": "images={{.ImageRecognitionEnabled}}"},
	}
	svc := adminconfig.NewService(store, nil, nil)
	renderer := NewAdminPromptRenderer(svc, "")

	for _, enabled := range []bool{true, false} {
		got, err := renderer.RenderCapturedChatSystemPrompt(context.Background(), CapturedPersona{
			TemplateBody: "images={{.ImageRecognitionEnabled}}", ImageRecognitionEnabled: enabled,
		}, 0, "gemma", "", "")
		if err != nil || got != fmt.Sprintf("images=%v", enabled) {
			t.Fatalf("captured %v rendered %q, %v", enabled, got, err)
		}
	}

	if got, err := renderer.RenderChatSystemPrompt(context.Background(), PromptScope{}, "gemma", "", ""); err != nil || got != "images=true" {
		t.Fatalf("fresh render = %q, %v", got, err)
	}
	svc.SetRecognizerAvailability(func(string) bool { return false })
	if got, err := renderer.RenderChatSystemPrompt(context.Background(), PromptScope{}, "gemma", "", ""); err != nil || got != "images=false" {
		t.Fatalf("an unavailable recognizer must render recognition off, got %q, %v", got, err)
	}
}

// The settings backup is not exercised through this stub.
func (s *promptStoreStub) ListChatSettings(context.Context) ([]adminconfig.ChatSettings, error) {
	return nil, nil
}
func (s *promptStoreStub) ListPromptTemplates(context.Context) ([]adminconfig.PromptTemplate, error) {
	return nil, nil
}
func (s *promptStoreStub) ReplaceConfiguration(context.Context, adminconfig.ConfigurationReplacement, int64) error {
	return nil
}

// adminconfig cannot import llm, so it repeats the text defaults of a fresh
// installation; a backup import resets absent fields to them.
func TestAdminconfigGlobalDefaultsMatchTheLLMDefaults(t *testing.T) {
	defaults := map[string]string{}
	for _, spec := range adminconfig.GlobalFieldSpecs() {
		defaults[spec.Name] = adminconfig.GlobalFieldDefault(spec)
	}

	for field, want := range map[string]string{
		"character_name": DefaultCharacterName,
		"language":       DefaultLanguage,
		"gender":         DefaultGender,
	} {
		if defaults[field] != want {
			t.Errorf("adminconfig default of %s = %q, llm default = %q", field, defaults[field], want)
		}
	}
}

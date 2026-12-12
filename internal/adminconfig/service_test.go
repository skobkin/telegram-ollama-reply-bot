package adminconfig

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type stubStore struct {
	global       GlobalSettings
	chat         ChatSettings
	chatFound    bool
	prompts      map[string]string
	whitelist    []int64
	whitelistHit bool
	policy       AccessPolicy
	chats        []ChatCatalogEntry
	// chatRows is what ListChatSettings returns.
	chatRows []ChatSettings
	// replaced records the ReplaceConfiguration calls; replaceErr fails them.
	replaced   []ConfigurationReplacement
	replaceErr error
}

func (s *stubStore) GetGlobalSettings(context.Context) (GlobalSettings, error) { return s.global, nil }
func (s *stubStore) SetGlobalField(context.Context, string, string, int64) error {
	return nil
}
func (s *stubStore) ApplySettingChanges(context.Context, int64, []StoredChange, int64) error {
	return nil
}
func (s *stubStore) GetChatSettings(context.Context, int64) (ChatSettings, bool, error) {
	return s.chat, s.chatFound, nil
}
func (s *stubStore) SetChatField(context.Context, int64, string, string, int64) error { return nil }
func (s *stubStore) ClearChatField(context.Context, int64, string, int64) error       { return nil }
func (s *stubStore) GetPromptTemplate(_ context.Context, feature PromptFeature, chatID int64) (string, bool, error) {
	key := fmt.Sprintf("%s:%d", feature, chatID)
	body, ok := s.prompts[key]

	return body, ok, nil
}
func (s *stubStore) SetPromptTemplate(_ context.Context, feature PromptFeature, chatID int64, body string, _ int64) error {
	if s.prompts == nil {
		s.prompts = map[string]string{}
	}
	s.prompts[fmt.Sprintf("%s:%d", feature, chatID)] = body

	return nil
}
func (s *stubStore) ClearPromptTemplate(_ context.Context, feature PromptFeature, chatID int64) error {
	delete(s.prompts, fmt.Sprintf("%s:%d", feature, chatID))

	return nil
}
func (s *stubStore) UpsertChatCatalog(_ context.Context, entry ChatCatalogEntry) error {
	for i, existing := range s.chats {
		if existing.ChatID == entry.ChatID {
			s.chats[i] = entry

			return nil
		}
	}
	s.chats = append(s.chats, entry)

	return nil
}
func (s *stubStore) ListChats(context.Context) ([]ChatCatalogEntry, error) { return s.chats, nil }
func (s *stubStore) AddWhitelistChat(_ context.Context, chatID int64, _ int64) error {
	for _, existing := range s.whitelist {
		if existing == chatID {
			return nil
		}
	}
	s.whitelist = append(s.whitelist, chatID)

	return nil
}
func (s *stubStore) RemoveWhitelistChat(_ context.Context, chatID int64) error {
	kept := make([]int64, 0, len(s.whitelist))
	for _, existing := range s.whitelist {
		if existing != chatID {
			kept = append(kept, existing)
		}
	}
	s.whitelist = kept

	return nil
}
func (s *stubStore) ListWhitelistChats(context.Context) ([]int64, error) { return s.whitelist, nil }
func (s *stubStore) IsChatWhitelisted(_ context.Context, chatID int64) (bool, error) {
	for _, existing := range s.whitelist {
		if existing == chatID {
			return true, nil
		}
	}

	return s.whitelistHit, nil
}
func (s *stubStore) GetAccessPolicy(context.Context) (AccessPolicy, error) {
	if s.policy == "" {
		return AccessPolicyAllowlist, nil
	}

	return s.policy, nil
}
func (s *stubStore) SetAccessPolicy(_ context.Context, policy AccessPolicy, _ int64) error {
	if !IsValidAccessPolicy(policy) {
		return fmt.Errorf("unsupported access policy %q", policy)
	}
	s.policy = policy

	return nil
}
func (s *stubStore) ListWhitelistEntries(context.Context) ([]WhitelistEntry, error) {
	entries := make([]WhitelistEntry, 0, len(s.whitelist))
	for _, chatID := range s.whitelist {
		entries = append(entries, WhitelistEntry{ChatID: chatID})
	}

	return entries, nil
}

func (s *stubStore) ListChatSettings(context.Context) ([]ChatSettings, error) {
	return s.chatRows, nil
}
func (s *stubStore) ListPromptTemplates(context.Context) ([]PromptTemplate, error) {
	keys := make([]string, 0, len(s.prompts))
	for key := range s.prompts {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	templates := make([]PromptTemplate, 0, len(keys))
	for _, key := range keys {
		cut := strings.LastIndex(key, ":")
		chatID, _ := strconv.ParseInt(key[cut+1:], 10, 64)
		template := PromptTemplate{Feature: PromptFeature(key[:cut]), ScopeType: SnapshotScopeGlobal, Template: s.prompts[key]}
		if chatID != 0 {
			template.ScopeType, template.ScopeID = SnapshotScopeChat, chatID
		}
		templates = append(templates, template)
	}

	return templates, nil
}

// ReplaceConfiguration records the call and applies the access and prompt
// parts, which the stub keeps; the global and chat parts are only recorded.
func (s *stubStore) ReplaceConfiguration(_ context.Context, replacement ConfigurationReplacement, _ int64) error {
	if s.replaceErr != nil {
		return s.replaceErr
	}
	s.replaced = append(s.replaced, replacement)
	s.policy = replacement.AccessPolicy
	s.whitelist = append([]int64(nil), replacement.Allowlist...)
	s.prompts = map[string]string{}
	for _, prompt := range replacement.Prompts {
		s.prompts[fmt.Sprintf("%s:%d", prompt.Feature, prompt.ScopeID)] = prompt.Template
	}

	return nil
}

func TestResolveChatConfigUsesChatOverrides(t *testing.T) {
	svc := NewService(&stubStore{
		global: GlobalSettings{
			CharacterName:            "global",
			Language:                 "Russian",
			Gender:                   "neutral",
			DefaultInteractivityMode: InteractivityDisabled,
		},
		chatFound: true,
		chat: ChatSettings{
			CharacterName:     "kitsune",
			Language:          "English",
			Gender:            "female",
			InteractivityMode: InteractivityMentionsReplies,
			HasInteractivity:  true,
		},
	}, nil, nil)

	resolved, err := svc.ResolveChatConfig(context.Background(), 1)
	if err != nil {
		t.Fatalf("resolve chat config: %v", err)
	}

	if resolved.CharacterName != "kitsune" || resolved.Language != "English" || resolved.Gender != "female" || resolved.InteractivityMode != InteractivityMentionsReplies {
		t.Fatalf("unexpected resolved config: %+v", resolved)
	}
}

func TestResolveChatConfigFallsBackToGlobalCharacterName(t *testing.T) {
	svc := NewService(&stubStore{
		global: GlobalSettings{
			CharacterName:            "global",
			Language:                 "Russian",
			Gender:                   "neutral",
			DefaultInteractivityMode: InteractivityDisabled,
		},
		chatFound: true,
		chat: ChatSettings{
			Language: "English",
		},
	}, nil, nil)

	resolved, err := svc.ResolveChatConfig(context.Background(), 1)
	if err != nil {
		t.Fatalf("resolve chat config: %v", err)
	}

	if resolved.CharacterName != "global" {
		t.Fatalf("expected global character name fallback, got %q", resolved.CharacterName)
	}
}

func TestResolveChatConfigAutoSummaryInheritsAndOverrides(t *testing.T) {
	tests := []struct {
		name   string
		global GlobalSettings
		chat   ChatSettings
		want   bool
	}{
		{
			name:   "default off",
			global: GlobalSettings{},
			chat:   ChatSettings{},
			want:   false,
		},
		{
			name:   "global on, chat inherits",
			global: GlobalSettings{DefaultAutoSummaryEnabled: true},
			chat:   ChatSettings{},
			want:   true,
		},
		{
			name:   "global on, chat overrides off",
			global: GlobalSettings{DefaultAutoSummaryEnabled: true},
			chat:   ChatSettings{AutoSummaryEnabled: BoolPointer(false)},
			want:   false,
		},
		{
			name:   "global off, chat overrides on",
			global: GlobalSettings{},
			chat:   ChatSettings{AutoSummaryEnabled: BoolPointer(true)},
			want:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewService(&stubStore{global: tt.global, chatFound: true, chat: tt.chat}, nil, nil)

			resolved, err := svc.ResolveChatConfig(context.Background(), 1)
			if err != nil {
				t.Fatalf("resolve chat config: %v", err)
			}
			if resolved.AutoSummaryEnabled != tt.want {
				t.Fatalf("AutoSummaryEnabled = %v, want %v", resolved.AutoSummaryEnabled, tt.want)
			}
		})
	}
}

func TestResolveChatConfigAutoSummaryWithoutChatRowUsesGlobal(t *testing.T) {
	svc := NewService(&stubStore{global: GlobalSettings{DefaultAutoSummaryEnabled: true}}, nil, nil)

	resolved, err := svc.ResolveChatConfig(context.Background(), 1)
	if err != nil {
		t.Fatalf("resolve chat config: %v", err)
	}
	if !resolved.AutoSummaryEnabled {
		t.Fatalf("expected global default true when chat row is missing")
	}
}

func TestShouldAllowChatBypassesWhitelistForAdminDM(t *testing.T) {
	svc := NewService(&stubStore{whitelist: []int64{1}, whitelistHit: false}, nil, nil)

	allowed, err := svc.ShouldAllowChat(context.Background(), 123, true)
	if err != nil {
		t.Fatalf("should allow chat: %v", err)
	}
	if !allowed {
		t.Fatalf("expected admin DM to bypass whitelist")
	}
}

func TestPromptFeaturesExcludesToolUse(t *testing.T) {
	svc := NewService(&stubStore{}, nil, nil)

	features := svc.PromptFeatures()
	expected := []PromptFeature{PromptFeatureChat, PromptFeatureSummarize, PromptFeatureImageRecognition}
	if fmt.Sprint(features) != fmt.Sprint(expected) {
		t.Fatalf("unexpected prompt features: got %v want %v", features, expected)
	}
}

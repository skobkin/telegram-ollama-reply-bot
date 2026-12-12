package adminconfig

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"text/template"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
)

// BuiltinTemplates supplies the built-in prompt body per feature. The wiring
// layer provides the real constants (from internal/llm) so this package stays
// free of the llm import.
type BuiltinTemplates map[PromptFeature]string

// PromptValidator checks a prompt template body for a feature. The real
// implementation (execute-level validation from internal/llm) is injected at
// wiring time; a nil validator falls back to parse-only checks.
type PromptValidator func(feature PromptFeature, body string) error

type Service struct {
	store           Store
	builtins        BuiltinTemplates
	promptValidator PromptValidator
	// recognizerAvailable reports whether an image recognizer can serve
	// requests in this deployment; nil treats every recognizer as available.
	recognizerAvailable func(name string) bool
	// globalChanged is notified after a global setting is stored.
	globalChanged func(ctx context.Context, field, value string, actorID int64)
	// builtinProfiles supplies the coefficients of the built-in profiles a new
	// custom profile can be copied from; nil refuses copying a built-in.
	builtinProfiles BuiltinProfileSource
	// profilesChanged is notified after each stored change of the custom
	// profile catalog.
	profilesChanged func(ctx context.Context) error
	// profilesReloadFailed receives the error of a catalog reload that failed
	// after a retry.
	profilesReloadFailed func(err error)
	// auditor receives one event per stored configuration change; nil means
	// no auditing.
	auditor audit.Recorder
	// logger receives audit failures; nil means slog.Default().
	logger *slog.Logger
	// writeMu serializes settings writes: batches read current values and
	// write under it, so single-field writes (the Telegram menu) cannot slip
	// in between a batch's staleness check and its commit.
	writeMu sync.Mutex
	// clock overrides time.Now in tests.
	clock func() time.Time
}

func NewService(store Store, builtins BuiltinTemplates, promptValidator PromptValidator) *Service {
	return &Service{store: store, builtins: builtins, promptValidator: promptValidator}
}

// SetRecognizerAvailability installs the deployment's check of which image
// recognizers can serve requests. It is set once at wiring time, before the
// service resolves any chat.
func (s *Service) SetRecognizerAvailability(available func(name string) bool) {
	s.recognizerAvailable = available
}

// OnGlobalSettingChanged installs the hook notified after each stored global
// setting change, with the stored value and the admin who made it: settings
// that take effect process-wide (the log level) apply from there. It is set
// once at wiring time, before any admin can change a setting.
func (s *Service) OnGlobalSettingChanged(hook func(ctx context.Context, field, value string, actorID int64)) {
	s.globalChanged = hook
}

// notifyGlobalChanged calls the change hook, when one is installed.
func (s *Service) notifyGlobalChanged(ctx context.Context, field, value string, actorID int64) {
	if s.globalChanged != nil {
		s.globalChanged(ctx, field, value, actorID)
	}
}

// now returns the current time.
func (s *Service) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}

	return time.Now()
}

func (s *Service) Store() Store {
	return s.store
}

func (s *Service) GlobalFields() []string {
	fields := []string{
		"character_name", "language", "gender", "default_interactivity_mode",
		"default_auto_summary_enabled", "show_reply_previews", "default_preview_mode", "stale_message_age",
		"keep_tool_history", "web_search_enabled", "url_fetch_policy", "image_generation_enabled",
		"image_recognition_enabled", "describe_images_before_deciding", "scheduled_tasks_enabled", "chat_model", "summarize_model",
		"image_recognition_model", "image_generation_model",
		"systemone_model", "default_interaction_profile", "decision_instructions",
	}
	for _, spec := range RuntimeFieldSpecs() {
		fields = append(fields, spec.Name)
	}

	return fields
}

func (s *Service) ChatFields() []string {
	return []string{
		"character_name", "language", "gender", "interactivity_mode",
		"auto_summary_enabled", "preview_mode", "keep_tool_history", "web_search_enabled", "url_fetch_policy",
		"image_generation_enabled", "image_recognition_enabled", "describe_images_before_deciding", "scheduled_tasks_enabled",
		"chat_model", "systemone_model", "interaction_profile",
		"decision_instructions",
	}
}

func (s *Service) PromptFeatures() []PromptFeature {
	return []PromptFeature{PromptFeatureChat, PromptFeatureSummarize, PromptFeatureImageRecognition}
}

func IsPromptFeature(feature PromptFeature) bool {
	switch feature {
	case PromptFeatureChat, PromptFeatureSummarize, PromptFeatureImageRecognition:
		return true
	default:
		return false
	}
}

// CountChatsInheritingProfile counts catalog chats without their own
// interaction profile override; those chats follow the global default, so
// enabling or changing it reaches them. Used by the admin UI scope
// confirmation before a global default profile change.
func (s *Service) CountChatsInheritingProfile(ctx context.Context) (int, error) {
	chats, err := s.ChatList(ctx)
	if err != nil {
		return 0, err
	}

	count := 0
	for _, chat := range chats {
		settings, found, err := s.store.GetChatSettings(ctx, chat.ChatID)
		if err != nil {
			return 0, err
		}
		if !found || settings.InteractionProfile == "" {
			count++
		}
	}

	return count, nil
}

// ResolveChatConfig resolves one chat's effective settings (chatID 0 is the
// global scope). Image recognition is effective only while the selected
// recognizer is available: the switches stay stored as they are.
func (s *Service) ResolveChatConfig(ctx context.Context, chatID int64) (ResolvedChatConfig, error) {
	resolved, err := s.resolveChatConfig(ctx, chatID)
	if err != nil {
		return ResolvedChatConfig{}, err
	}
	if resolved.ImageRecognitionEnabled && s.recognizerAvailable != nil && !s.recognizerAvailable(resolved.Runtime.ImageRecognizer) {
		resolved.ImageRecognitionEnabled = false
	}

	return resolved, nil
}

func (s *Service) resolveChatConfig(ctx context.Context, chatID int64) (ResolvedChatConfig, error) {
	global, err := s.store.GetGlobalSettings(ctx)
	if err != nil {
		return ResolvedChatConfig{}, err
	}

	previewMode := global.DefaultPreviewMode
	if previewMode == "" {
		previewMode = PreviewModeTools
	}

	profile := global.DefaultInteractionProfile
	if profile == "" {
		profile = ProfileNonInteractive
	}

	fetchPolicy := global.URLFetchPolicy
	if fetchPolicy == "" {
		fetchPolicy = DefaultURLFetchPolicy
	}

	resolved := ResolvedChatConfig{
		CharacterName:                global.CharacterName,
		Language:                     global.Language,
		Gender:                       global.Gender,
		InteractivityMode:            global.DefaultInteractivityMode,
		AutoSummaryEnabled:           global.DefaultAutoSummaryEnabled,
		PreviewMode:                  previewMode,
		KeepToolHistory:              global.KeepToolHistory,
		WebSearchEnabled:             global.WebSearchEnabled,
		URLFetchPolicy:               fetchPolicy,
		ImageGenerationEnabled:       global.ImageGenerationEnabled,
		ChatModel:                    global.ChatModel,
		SummarizeModel:               cmp.Or(global.SummarizeModel, global.ChatModel),
		ImageRecognitionModel:        cmp.Or(global.ImageRecognitionModel, global.ChatModel),
		ImageGenerationModel:         global.ImageGenerationModel,
		SystemOneModel:               global.SystemOneModel,
		InteractionProfile:           profile,
		DecisionInstructions:         global.DecisionInstructions,
		ImageRecognitionEnabled:      global.ImageRecognitionEnabled,
		DescribeImagesBeforeDeciding: global.DescribeImagesBeforeDeciding,
		ScheduledTasksEnabled:        global.ScheduledTasksEnabled,
		Runtime:                      global.RuntimeOrDefault(),
	}

	if chatID == 0 {
		return resolved, nil
	}

	chat, ok, err := s.store.GetChatSettings(ctx, chatID)
	if err != nil {
		return ResolvedChatConfig{}, err
	}
	if !ok {
		if !global.ShowReplyPreviews {
			resolved.PreviewMode = PreviewModeOff
		}

		return resolved, nil
	}
	if chat.CharacterName != "" {
		resolved.CharacterName = chat.CharacterName
	}
	if chat.Language != "" {
		resolved.Language = chat.Language
	}
	if chat.Gender != "" {
		resolved.Gender = chat.Gender
	}
	if chat.HasInteractivity && chat.InteractivityMode != "" {
		resolved.InteractivityMode = chat.InteractivityMode
	}
	if chat.AutoSummaryEnabled != nil {
		resolved.AutoSummaryEnabled = *chat.AutoSummaryEnabled
	}
	if chat.HasPreviewMode && chat.PreviewMode != "" {
		resolved.PreviewMode = chat.PreviewMode
	}
	if chat.KeepToolHistory != nil {
		resolved.KeepToolHistory = *chat.KeepToolHistory
	}
	if chat.WebSearchEnabled != nil {
		resolved.WebSearchEnabled = *chat.WebSearchEnabled
	}
	if chat.URLFetchPolicy != "" {
		resolved.URLFetchPolicy = chat.URLFetchPolicy
	}
	if chat.ImageGenerationEnabled != nil {
		resolved.ImageGenerationEnabled = *chat.ImageGenerationEnabled
	}
	if chat.ImageRecognitionEnabled != nil {
		resolved.ImageRecognitionEnabled = *chat.ImageRecognitionEnabled
	}
	if chat.DescribeImagesBeforeDeciding != nil {
		resolved.DescribeImagesBeforeDeciding = *chat.DescribeImagesBeforeDeciding
	}
	if chat.ScheduledTasksEnabled != nil {
		resolved.ScheduledTasksEnabled = *chat.ScheduledTasksEnabled
	}
	if chat.ChatModel != "" {
		resolved.ChatModel = chat.ChatModel
	}
	if chat.SystemOneModel != "" {
		resolved.SystemOneModel = chat.SystemOneModel
	}
	if chat.InteractionProfile != "" {
		resolved.InteractionProfile = chat.InteractionProfile
	}
	if chat.DecisionInstructions != "" {
		resolved.DecisionInstructions = chat.DecisionInstructions
	}

	// The master switch outranks every per-chat override: stored overrides
	// stay preserved but inert while previews are globally disabled.
	if !global.ShowReplyPreviews {
		resolved.PreviewMode = PreviewModeOff
	}

	return resolved, nil
}

// ResolveRuntime returns a snapshot of the global runtime settings for one
// operation that has no chat to resolve.
func (s *Service) ResolveRuntime(ctx context.Context) (RuntimeSettings, error) {
	global, err := s.store.GetGlobalSettings(ctx)
	if err != nil {
		return RuntimeSettings{}, err
	}

	return global.RuntimeOrDefault(), nil
}

// StaleMessageAge returns how old a message may be before it gets no reply,
// from the global settings. The boolean is false when the rule is off. A store
// error is returned unchanged; the caller falls back to the default.
func (s *Service) StaleMessageAge(ctx context.Context) (time.Duration, bool, error) {
	global, err := s.store.GetGlobalSettings(ctx)
	if err != nil {
		return 0, false, err
	}

	age, enabled := global.StaleMessageAge.Duration()

	return age, enabled, nil
}

func (s *Service) HasAdmins(adminIDs []int64) bool {
	return len(adminIDs) > 0
}

func (s *Service) ChatList(ctx context.Context) ([]ChatCatalogEntry, error) {
	chats, err := s.store.ListChats(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(chats, func(i, j int) bool {
		if chats[i].LastSeenAt.Equal(chats[j].LastSeenAt) {
			return chats[i].ChatID < chats[j].ChatID
		}

		return chats[i].LastSeenAt.After(chats[j].LastSeenAt)
	})

	return chats, nil
}

func BoolPointer(v bool) *bool {
	return &v
}

func ValidatePrompt(feature PromptFeature, body string) error {
	if !IsPromptFeature(feature) {
		return fmt.Errorf("unknown prompt feature %q", feature)
	}

	if _, err := template.New(string(feature)).Parse(body); err != nil {
		return fmt.Errorf("parse template %s: %w", feature, err)
	}

	return nil
}

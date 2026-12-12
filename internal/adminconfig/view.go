package adminconfig

import (
	"context"
	"strconv"
)

// ValueSource reports where an effective chat value comes from. It is
// existence-based, not equality-based: a chat override is an override even
// when its value happens to equal the global value.
type ValueSource string

const (
	// SourceGlobal means the value is inherited from global settings.
	SourceGlobal ValueSource = "global"
	// SourceChatOverride means a chat-level row stores this field.
	SourceChatOverride ValueSource = "chat_override"
)

// EffectiveField pairs a field spec with its effective value and origin.
type EffectiveField struct {
	Spec        FieldSpec
	Effective   string
	Source      ValueSource
	GlobalValue string
	Overridden  bool
}

// EffectiveChatConfig is the per-chat settings model with per-field sources.
type EffectiveChatConfig struct {
	ChatID      int64
	Fields      []EffectiveField
	Allowlisted bool
}

// EffectiveChatConfig loads the per-chat view: every chat field with its
// effective value, its source (inherited vs override), and the global value
// it would inherit. Chats without a settings row report every field as
// inherited.
func (s *Service) EffectiveChatConfig(ctx context.Context, chatID int64) (EffectiveChatConfig, error) {
	global, err := s.store.GetGlobalSettings(ctx)
	if err != nil {
		return EffectiveChatConfig{}, err
	}

	chat, found, err := s.store.GetChatSettings(ctx, chatID)
	if err != nil {
		return EffectiveChatConfig{}, err
	}

	specs := ChatFieldSpecs()
	fields := make([]EffectiveField, 0, len(specs))
	for _, spec := range specs {
		fields = append(fields, effectiveChatField(spec, global, chat, found))
	}

	allowlisted, err := s.store.IsChatWhitelisted(ctx, chatID)
	if err != nil {
		return EffectiveChatConfig{}, err
	}

	return EffectiveChatConfig{ChatID: chatID, Fields: fields, Allowlisted: allowlisted}, nil
}

func effectiveChatField(spec FieldSpec, global GlobalSettings, chat ChatSettings, found bool) EffectiveField {
	field := EffectiveField{Spec: spec, Source: SourceGlobal}

	switch spec.Name {
	case "character_name":
		field.GlobalValue = global.CharacterName
		if found && chat.CharacterName != "" {
			field.Effective, field.Source, field.Overridden = chat.CharacterName, SourceChatOverride, true
		}
	case "language":
		field.GlobalValue = global.Language
		if found && chat.Language != "" {
			field.Effective, field.Source, field.Overridden = chat.Language, SourceChatOverride, true
		}
	case "gender":
		field.GlobalValue = global.Gender
		if found && chat.Gender != "" {
			field.Effective, field.Source, field.Overridden = chat.Gender, SourceChatOverride, true
		}
	case "interactivity_mode":
		field.GlobalValue = string(global.DefaultInteractivityMode)
		if found && chat.HasInteractivity && chat.InteractivityMode != "" {
			field.Effective, field.Source, field.Overridden = string(chat.InteractivityMode), SourceChatOverride, true
		}
	case "auto_summary_enabled":
		field.GlobalValue = strconv.FormatBool(global.DefaultAutoSummaryEnabled)
		if found && chat.AutoSummaryEnabled != nil {
			field.Effective, field.Source, field.Overridden = strconv.FormatBool(*chat.AutoSummaryEnabled), SourceChatOverride, true
		}
	case "preview_mode":
		field.GlobalValue = string(global.DefaultPreviewMode)
		if found && chat.HasPreviewMode && chat.PreviewMode != "" {
			field.Effective, field.Source, field.Overridden = string(chat.PreviewMode), SourceChatOverride, true
		}
	case "keep_tool_history":
		field.GlobalValue = strconv.FormatBool(global.KeepToolHistory)
		if found && chat.KeepToolHistory != nil {
			field.Effective, field.Source, field.Overridden = strconv.FormatBool(*chat.KeepToolHistory), SourceChatOverride, true
		}
	case "web_search_enabled":
		field.GlobalValue = strconv.FormatBool(global.WebSearchEnabled)
		if found && chat.WebSearchEnabled != nil {
			field.Effective, field.Source, field.Overridden = strconv.FormatBool(*chat.WebSearchEnabled), SourceChatOverride, true
		}
	case "url_fetch_policy":
		field.GlobalValue = string(global.URLFetchPolicy)
		if field.GlobalValue == "" {
			field.GlobalValue = string(DefaultURLFetchPolicy)
		}
		if found && chat.URLFetchPolicy != "" {
			field.Effective, field.Source, field.Overridden = string(chat.URLFetchPolicy), SourceChatOverride, true
		}
	case "image_generation_enabled":
		field.GlobalValue = strconv.FormatBool(global.ImageGenerationEnabled)
		if found && chat.ImageGenerationEnabled != nil {
			field.Effective, field.Source, field.Overridden = strconv.FormatBool(*chat.ImageGenerationEnabled), SourceChatOverride, true
		}
	case "image_recognition_enabled":
		field.GlobalValue = strconv.FormatBool(global.ImageRecognitionEnabled)
		if found && chat.ImageRecognitionEnabled != nil {
			field.Effective, field.Source, field.Overridden = strconv.FormatBool(*chat.ImageRecognitionEnabled), SourceChatOverride, true
		}
	case "describe_images_before_deciding":
		field.GlobalValue = strconv.FormatBool(global.DescribeImagesBeforeDeciding)
		if found && chat.DescribeImagesBeforeDeciding != nil {
			field.Effective, field.Source, field.Overridden = strconv.FormatBool(*chat.DescribeImagesBeforeDeciding), SourceChatOverride, true
		}
	case "scheduled_tasks_enabled":
		field.GlobalValue = strconv.FormatBool(global.ScheduledTasksEnabled)
		if found && chat.ScheduledTasksEnabled != nil {
			field.Effective, field.Source, field.Overridden = strconv.FormatBool(*chat.ScheduledTasksEnabled), SourceChatOverride, true
		}
	case "chat_model":
		field.GlobalValue = global.ChatModel
		if found && chat.ChatModel != "" {
			field.Effective, field.Source, field.Overridden = chat.ChatModel, SourceChatOverride, true
		}
	case "systemone_model":
		field.GlobalValue = global.SystemOneModel
		if found && chat.SystemOneModel != "" {
			field.Effective, field.Source, field.Overridden = chat.SystemOneModel, SourceChatOverride, true
		}
	case "interaction_profile":
		field.GlobalValue = string(global.DefaultInteractionProfile)
		if found && chat.InteractionProfile != "" {
			field.Effective, field.Source, field.Overridden = string(chat.InteractionProfile), SourceChatOverride, true
		}
	case "decision_instructions":
		field.GlobalValue = global.DecisionInstructions
		if found && chat.DecisionInstructions != "" {
			field.Effective, field.Source, field.Overridden = chat.DecisionInstructions, SourceChatOverride, true
		}
	}

	if field.Effective == "" {
		field.Effective = field.GlobalValue
	}

	return field
}

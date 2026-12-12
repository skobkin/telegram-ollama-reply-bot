package adminconfig

import "slices"

// Section is one group of settings, the same in both scopes; only the storage
// names differ. Both admin UIs read this table, so a new setting is one
// FieldSpec plus one entry here. Codes are stable identifiers (the Telegram
// menu carries them in callback data). A section with children is a sub-hub
// that lists them instead of fields; a child opens only from its parent. A
// section without chat fields or children is global-only.
type Section struct {
	Code     string
	Title    string
	Global   []string
	Chat     []string
	Parent   string
	Children []string
}

// AvailableIn reports whether the section has anything to show in a scope.
func (s Section) AvailableIn(global bool) bool {
	return global || len(s.Chat) > 0 || len(s.Children) > 0
}

// systemOneModelName is the decision model field, listed in both the Models
// and the Interactivity sections.
const systemOneModelName = "systemone_model"

// sectionTable is the home of every setting: a new field goes into exactly the
// section an admin would look for it in. Decision instructions live with the
// prompts.
var sectionTable = []Section{
	{
		Code:   "pe",
		Title:  "👤 Persona",
		Global: []string{"character_name", "language", "gender"},
		Chat:   []string{"character_name", "language", "gender"},
	},
	{
		Code:  "md",
		Title: "🤖 Models",
		Global: []string{
			"chat_model", "summarize_model", "image_recognition_model",
			"image_generation_model", systemOneModelName,
		},
		Chat: []string{"chat_model", systemOneModelName},
	},
	{
		Code:  "ia",
		Title: "🧠 Interactivity",
		Global: []string{
			"default_interactivity_mode", "default_interaction_profile", systemOneModelName,
			"decision_history_limit", "decision_timeout", "decision_input_budget_bytes",
			"describe_images_before_deciding",
		},
		Chat: []string{"interactivity_mode", "interaction_profile", systemOneModelName, "describe_images_before_deciding"},
	},
	{
		Code:  "rs",
		Title: "💬 Replies & history",
		Global: []string{
			"show_reply_previews", "default_preview_mode", "processing_timeout",
			"history_window", "history_summary_threshold", "stale_message_age",
		},
		Chat: []string{"preview_mode"},
	},
	{
		Code:  "ls",
		Title: "📰 Link summaries",
		Global: []string{
			"default_auto_summary_enabled", "auto_summary_min_text_length",
			"auto_summary_url_cooldown", "auto_summary_max_links",
		},
		Chat: []string{"auto_summary_enabled"},
	},
	{
		Code:     "tl",
		Title:    "🛠 Tools",
		Children: []string{"tg", "tw", "ti", "ts"},
	},
	{
		Code:   "tg",
		Title:  "⚙ General",
		Parent: "tl",
		Global: []string{"tool_loop_max_iterations", "keep_tool_history", "sticker_proactive_cooldown"},
		Chat:   []string{"keep_tool_history"},
	},
	{
		Code:   "tw",
		Title:  "🔍 Web",
		Parent: "tl",
		Global: []string{
			"web_search_enabled", "search_providers", "url_fetch_policy", "fetch_timeout",
			"fetch_max_body_bytes", "fetch_max_redirects", "fetch_user_agent", "content_extractors",
		},
		Chat: []string{"web_search_enabled", "url_fetch_policy"},
	},
	{
		Code:   "ti",
		Title:  "🖼 Images",
		Parent: "tl",
		Global: []string{
			"image_recognition_enabled", "image_recognizer", "image_generation_enabled",
			"image_generation_cooldown", "image_generation_timeout", "image_generation_max_concurrent",
		},
		Chat: []string{"image_recognition_enabled", "image_generation_enabled"},
	},
	{
		Code:   "ts",
		Title:  "🕛 Scheduled tasks",
		Parent: "tl",
		Global: []string{
			"scheduled_tasks_enabled", "scheduled_tasks_max_per_chat",
			"scheduled_tasks_pause_after_failures", "scheduled_task_timeout",
		},
		Chat: []string{"scheduled_tasks_enabled"},
	},
	{
		Code:   "sy",
		Title:  "⚙ System",
		Global: []string{"log_level", "audit_retention_days"},
	},
}

// Sections returns the settings sections in display order. The result is a
// copy: callers may not alter the catalogue through it.
func Sections() []Section {
	sections := make([]Section, len(sectionTable))
	for i, section := range sectionTable {
		sections[i] = section.clone()
	}

	return sections
}

// SectionByCode finds one section by its code.
func SectionByCode(code string) (Section, bool) {
	index := slices.IndexFunc(sectionTable, func(s Section) bool { return s.Code == code })
	if index < 0 {
		return Section{}, false
	}

	return sectionTable[index].clone(), true
}

func (s Section) clone() Section {
	s.Global = slices.Clone(s.Global)
	s.Chat = slices.Clone(s.Chat)
	s.Children = slices.Clone(s.Children)

	return s
}

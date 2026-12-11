package adminui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// settingsSection is one group of settings, the same in both scopes; only the
// storage names differ. Codes travel in callback data. A section with
// children is a sub-hub that lists them instead of fields; a child opens only
// from its parent. A section without chat fields or children is global-only.
type settingsSection struct {
	code     string
	title    string
	global   []string
	chat     []string
	parent   string
	children []string
}

// availableIn reports whether the section has anything to show in a scope.
func (s settingsSection) availableIn(global bool) bool {
	return global || len(s.chat) > 0 || len(s.children) > 0
}

// settingsSections is the home of every setting: a new field goes into exactly
// the section an admin would look for it in. Decision instructions live with
// the prompts.
var settingsSections = []settingsSection{
	{
		code:   "pe",
		title:  "👤 Persona",
		global: []string{"character_name", "language", "gender"},
		chat:   []string{"character_name", "language", "gender"},
	},
	{
		code:  "md",
		title: "🤖 Models",
		global: []string{
			"chat_model", "summarize_model", "image_recognition_model",
			"image_generation_model", systemOneModelField,
		},
		chat: []string{"chat_model", systemOneModelField},
	},
	{
		code:  "ia",
		title: "🧠 Interactivity",
		global: []string{
			"default_interactivity_mode", "default_interaction_profile", systemOneModelField,
			"decision_history_limit", "decision_timeout", "decision_input_budget_bytes",
			"describe_images_before_deciding",
		},
		chat: []string{"interactivity_mode", "interaction_profile", systemOneModelField, "describe_images_before_deciding"},
	},
	{
		code:  "rs",
		title: "💬 Replies & history",
		global: []string{
			"show_reply_previews", "default_preview_mode", "processing_timeout",
			"history_window", "history_summary_threshold",
		},
		chat: []string{"preview_mode"},
	},
	{
		code:  "ls",
		title: "📰 Link summaries",
		global: []string{
			"default_auto_summary_enabled", "auto_summary_min_text_length",
			"auto_summary_url_cooldown", "auto_summary_max_links",
		},
		chat: []string{"auto_summary_enabled"},
	},
	{
		code:     "tl",
		title:    "🛠 Tools",
		children: []string{"tg", "tw", "ti"},
	},
	{
		code:   "tg",
		title:  "⚙ General",
		parent: "tl",
		global: []string{"tool_loop_max_iterations", "keep_tool_history", "sticker_proactive_cooldown"},
		chat:   []string{"keep_tool_history"},
	},
	{
		code:   "tw",
		title:  "🔍 Web",
		parent: "tl",
		global: []string{
			"web_search_enabled", "search_providers", "url_fetch_policy", "fetch_timeout",
			"fetch_max_body_bytes", "fetch_max_redirects", "fetch_user_agent", "content_extractors",
		},
		chat: []string{"web_search_enabled", "url_fetch_policy"},
	},
	{
		code:   "ti",
		title:  "🖼 Images",
		parent: "tl",
		global: []string{
			"image_recognition_enabled", "image_recognizer", "image_generation_enabled",
			"image_generation_cooldown", "image_generation_timeout", "image_generation_max_concurrent",
		},
		chat: []string{"image_recognition_enabled", "image_generation_enabled"},
	},
	{
		code:   "sy",
		title:  "⚙ System",
		global: []string{"log_level"},
	},
}

func sectionByCode(code string) (settingsSection, bool) {
	index := slices.IndexFunc(settingsSections, func(s settingsSection) bool { return s.code == code })
	if index < 0 {
		return settingsSection{}, false
	}

	return settingsSections[index], true
}

// previewFieldNames lists the chat fields governed by the preview master
// switch; they disappear from chat screens while previews are globally off.
var previewFieldNames = map[string]bool{
	"preview_mode":      true,
	"keep_tool_history": true,
}

// fieldHidden reports whether a setting has no effect in this deployment,
// scope or the current global settings. Hiding is render-time only: stored
// values stay untouched.
func (c *Controller) fieldHidden(name string, global bool, settings adminconfig.GlobalSettings) bool {
	switch {
	case !global && !settings.ShowReplyPreviews && previewFieldNames[name]:
		return true
	case name == "image_recognition_model":
		// MiniMax takes no model selection.
		return settings.RuntimeOrDefault().ImageRecognizer == adminconfig.RecognizerMiniMaxVLM
	case name == "web_search_enabled", name == "search_providers":
		return c.opts.HideWebSearch
	case name == "image_generation_enabled", name == "image_generation_model",
		name == "image_generation_cooldown", name == "image_generation_timeout",
		name == "image_generation_max_concurrent":
		return c.opts.HideImageGeneration
	default:
		return false
	}
}

// settingValue is one setting as a scope sees it.
type settingValue struct {
	spec       adminconfig.FieldSpec
	value      string // raw effective value
	overridden bool
}

// scopeSettings reads every setting of a scope (chatID 0 is global) by name.
func (c *Controller) scopeSettings(ctx context.Context, chatID int64) (map[string]settingValue, adminconfig.GlobalSettings, bool, error) {
	global, err := c.service.Store().GetGlobalSettings(ctx)
	if err != nil {
		return nil, global, false, err
	}

	values := map[string]settingValue{}
	if chatID == 0 {
		for _, spec := range adminconfig.GlobalFieldSpecs() {
			values[spec.Name] = settingValue{spec: spec, value: globalSettingsValue(global, spec)}
		}

		return values, global, false, nil
	}

	view, err := c.service.EffectiveChatConfig(ctx, chatID)
	if err != nil {
		return nil, global, false, err
	}
	for _, field := range view.Fields {
		values[field.Spec.Name] = settingValue{spec: field.Spec, value: field.Effective, overridden: field.Overridden}
	}

	return values, global, view.Allowlisted, nil
}

// HubData feeds the settings hub of one scope.
type HubData struct {
	Global bool
	// Chat header and access state; unused in the global scope.
	ChatID      int64
	ChatName    string
	ChatType    string
	AccessLine  string
	Allowlisted bool

	Mode              string
	ModeOverridden    bool
	Profile           string
	ProfileOverridden bool
	// MissingModel marks an interactive profile without a decision model.
	MissingModel bool

	SettingOverrides []string
	PromptOverrides  []string
}

func (b screenBuilder) hub(data HubData) *Screen {
	var text strings.Builder
	if data.Global {
		text.WriteString("🌍 Global settings\n\n")
	} else {
		fmt.Fprintf(&text, "💬 %s — %s — ID: %d\n\n", truncateRunes(data.ChatName, 48), chatTypeShort(data.ChatType), data.ChatID)
		fmt.Fprintf(&text, "Access: %s\n", data.AccessLine)
	}
	fmt.Fprintf(&text, "Interactivity: %s%s\n", adminconfig.InteractivityModeLabel(adminconfig.InteractivityMode(data.Mode)), sourceMark(data.ModeOverridden))
	fmt.Fprintf(&text, "Profile: %s%s\n", adminconfig.InteractionProfileLabel(adminconfig.InteractionProfile(data.Profile)), sourceMark(data.ProfileOverridden))
	if data.MissingModel {
		text.WriteString("⚠️ No decision model: decision features stay off in this scope.\n")
	}
	if !data.Global {
		writeOverrides(&text, data.SettingOverrides, data.PromptOverrides)
	}

	section := func(code string) Button {
		found, _ := sectionByCode(code)

		return b.btn(found.title+" ›", VerbSection, code)
	}
	last := ButtonRow{b.btn("📝 Prompts ›", VerbPrompts)}
	if data.Global {
		last = append(last, section("sy"))
	}
	rows := []ButtonRow{
		{section("pe"), section("md")},
		{section("ia"), section("rs")},
		{section("ls"), section("tl")},
		last,
	}
	if !data.Global {
		verb, label := VerbAllowAdd, "✅ Add to allowlist"
		if data.Allowlisted {
			verb, label = VerbAllowRem, "🚫 Remove from allowlist"
		}
		rows = append(rows,
			ButtonRow{b.btn(label, verb, strconv.FormatInt(data.ChatID, 10))},
			ButtonRow{b.danger("↺ Reset settings (keep prompts)", VerbResetChat)},
			ButtonRow{b.danger("↺ Reset ALL", VerbResetAll)},
		)
	}
	rows = append(rows, b.footerRow())

	return &Screen{Text: text.String(), Rows: rows}
}

func writeOverrides(text *strings.Builder, settings, prompts []string) {
	if len(settings)+len(prompts) == 0 {
		text.WriteString("\nOverrides: none — everything is inherited.\n")

		return
	}

	var counts []string
	if n := len(settings); n > 0 {
		counts = append(counts, countOf(n, "setting"))
	}
	if n := len(prompts); n > 0 {
		counts = append(counts, countOf(n, "prompt"))
	}
	fmt.Fprintf(text, "\nOverrides: %s\n", strings.Join(counts, ", "))
	if len(settings) > 0 {
		fmt.Fprintf(text, "• Settings: %s\n", strings.Join(settings, ", "))
	}
	if len(prompts) > 0 {
		fmt.Fprintf(text, "• Prompts: %s\n", strings.Join(prompts, ", "))
	}
}

func countOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}

	return strconv.Itoa(n) + " " + noun + "s"
}

func (c *Controller) hubData(ctx context.Context, chatID int64) (HubData, error) {
	values, global, allowlisted, err := c.scopeSettings(ctx, chatID)
	if err != nil {
		return HubData{}, err
	}

	data := HubData{Global: chatID == 0, ChatID: chatID, Allowlisted: allowlisted}
	mode, profile := values["interactivity_mode"], values["interaction_profile"]
	if data.Global {
		mode, profile = values["default_interactivity_mode"], values["default_interaction_profile"]
	}
	data.Mode, data.ModeOverridden = mode.value, mode.overridden
	data.Profile, data.ProfileOverridden = profile.value, profile.overridden
	if data.Profile == "" {
		data.Profile = string(adminconfig.ProfileNonInteractive)
	}
	data.MissingModel = data.Profile != string(adminconfig.ProfileNonInteractive) && values[systemOneModelField].value == ""
	if data.Global {
		return data, nil
	}

	policy, err := c.service.AccessPolicy(ctx)
	if err != nil {
		return HubData{}, err
	}
	data.AccessLine = accessStatusLabel(policy, allowlisted)
	entry, found := c.catalogEntry(ctx, chatID)
	data.ChatName, data.ChatType = fmt.Sprintf("chat %d", chatID), entry.ChatType
	if found {
		data.ChatName = ChatEntryName(entry)
	}

	// Every stored override is listed, hidden ones too: a reset removes them.
	for _, spec := range adminconfig.ChatFieldSpecs() {
		if !values[spec.Name].overridden || spec.Name == string(decisionInstructions) {
			continue
		}
		label := spec.Label
		if c.fieldHidden(spec.Name, false, global) {
			label += " (inactive)"
		}
		data.SettingOverrides = append(data.SettingOverrides, label)
	}
	overview, err := c.promptOverview(ctx, chatID)
	if err != nil {
		return HubData{}, err
	}
	for _, status := range overview {
		if status.HasChatStored {
			data.PromptOverrides = append(data.PromptOverrides, promptFeatureLabel(status.Feature))
		}
	}

	return data, nil
}

// SectionField is one setting button of a section screen.
type SectionField struct {
	Spec       adminconfig.FieldSpec
	Value      string // raw effective value
	Overridden bool
}

// SectionData feeds one section screen.
type SectionData struct {
	Title    string
	Global   bool
	ChatName string
	Fields   []SectionField
	// Children are the sub-sections of a sub-hub, in order; a sub-hub has
	// no fields of its own.
	Children []settingsSection
	// Status lines describe the section's current state, such as a setting
	// combination that cannot work; they render under the title.
	Status []string
}

// sectionValueRunes bounds the value part of a section button; labels are
// never cut.
const sectionValueRunes = 32

func (b screenBuilder) section(data SectionData) *Screen {
	var text strings.Builder
	scope := "🌍 Global"
	if !data.Global {
		scope = "💬 " + truncateRunes(data.ChatName, 40)
	}
	fmt.Fprintf(&text, "%s — %s\n", data.Title, scope)
	for _, line := range data.Status {
		fmt.Fprintf(&text, "\n%s\n", line)
	}

	rows := make([]ButtonRow, 0, len(data.Fields)+len(data.Children)+1)
	for _, child := range data.Children {
		rows = append(rows, ButtonRow{b.btn(child.title+" ›", VerbSection, child.code)})
	}
	if len(data.Fields)+len(data.Children) == 0 {
		text.WriteString("\nNo settings are available here right now.\n")
	}
	for _, field := range data.Fields {
		code, _ := FieldCode(field.Spec.Name)
		label := field.Spec.Label + ": " + truncateRunes(formatValue(field.Spec, field.Value), sectionValueRunes)
		if !data.Global {
			if field.Overridden {
				label += " · override"
			} else {
				label += " · global"
			}
		}
		rows = append(rows, ButtonRow{b.btn(label+" ›", VerbField, code)})

		writeFieldHelp(&text, field.Spec)
	}
	rows = append(rows, b.footerRow())

	return &Screen{Text: text.String(), Rows: rows}
}

// writeFieldHelp explains one setting: what it does and which values it
// takes. Settings without either write nothing.
func writeFieldHelp(text *strings.Builder, spec adminconfig.FieldSpec) {
	constraints := spec.ConstraintsLine()
	if spec.Help == "" && constraints == "" {
		return
	}
	fmt.Fprintf(text, "\n%s: %s\n", spec.Label, spec.Help)
	if constraints != "" {
		fmt.Fprintf(text, "%s\n", constraints)
	}
}

func (c *Controller) sectionData(ctx context.Context, state ScreenState) (SectionData, error) {
	section, ok := sectionByCode(state.Section)
	if !ok {
		return SectionData{}, fmt.Errorf("unknown settings section %q", state.Section)
	}
	if len(section.children) > 0 {
		data := SectionData{Title: section.title, Global: state.ChatID == 0}
		if !data.Global {
			data.ChatName = c.chatDisplayName(ctx, state.ChatID)
		}
		for _, code := range section.children {
			child, _ := sectionByCode(code)
			if child.availableIn(data.Global) {
				data.Children = append(data.Children, child)
			}
		}

		return data, nil
	}
	values, global, _, err := c.scopeSettings(ctx, state.ChatID)
	if err != nil {
		return SectionData{}, err
	}

	data := SectionData{Title: section.title, Global: state.ChatID == 0}
	names := section.global
	if !data.Global {
		names = section.chat
		data.ChatName = c.chatDisplayName(ctx, state.ChatID)
	}
	for _, name := range names {
		setting, found := values[name]
		if !found || c.fieldHidden(name, data.Global, global) {
			continue
		}
		data.Fields = append(data.Fields, SectionField{Spec: setting.spec, Value: setting.value, Overridden: setting.overridden})
	}
	data.Status = c.sectionStatus(section.code, global)

	return data, nil
}

// sectionStatus returns the status lines of one section, computed from the
// global settings.
func (c *Controller) sectionStatus(code string, global adminconfig.GlobalSettings) []string {
	var lines []string
	if code == "ti" {
		lines = append(lines, c.recognizerStatus(global))
	}
	if code == "ti" && !c.opts.HideImageGeneration {
		runtime := global.RuntimeOrDefault()
		if recommended, short := runtime.ImageGenerationDeadlineShortfall(); short {
			lines = append(lines, fmt.Sprintf(
				"⚠️ Processing timeout %s is shorter than %s, the generation timeout plus time for the replies around it: image requests may be declined. Raise it in 💬 Replies & history.",
				adminconfig.FormatDuration(runtime.ProcessingTimeout), adminconfig.FormatDuration(recommended)))
		}
	}

	return lines
}

// recognizerStatus is the Images status line about image recognition: the
// selected recognizer, where it connects and with which model, or why
// recognition is off when the recognizer is unavailable in this deployment.
func (c *Controller) recognizerStatus(global adminconfig.GlobalSettings) string {
	recognizer := global.RuntimeOrDefault().ImageRecognizer
	label := recognizer
	for _, option := range adminconfig.RecognizerEnumOptions() {
		if option.Value == recognizer {
			label = option.Label
		}
	}

	if reason, unavailable := c.opts.Unavailable["image_recognizer"][recognizer]; unavailable {
		return fmt.Sprintf("⚠️ %s is selected, but %s: image recognition is off.", label, reason)
	}
	if recognizer != adminconfig.RecognizerOpenAICompat {
		return "🔎 Image recognition: " + label
	}

	endpoint := c.opts.ImageRecognitionEndpoint
	if endpoint == "" {
		endpoint = "main connector"
	}
	modelPart := "⚠️ no model selected"
	switch {
	case global.ImageRecognitionModel != "":
		modelPart = "model " + global.ImageRecognitionModel
	case global.ChatModel != "":
		modelPart = "model " + global.ChatModel + " (the chat model)"
	}

	return fmt.Sprintf("🔎 Image recognition: %s · %s · %s", label, endpoint, modelPart)
}

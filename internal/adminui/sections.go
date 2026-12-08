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
// storage names differ. Codes travel in callback data.
type settingsSection struct {
	code   string
	title  string
	global []string
	chat   []string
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
		code:   "ia",
		title:  "🧠 Interactivity",
		global: []string{"default_interactivity_mode", "default_interaction_profile", systemOneModelField},
		chat:   []string{"interactivity_mode", "interaction_profile", systemOneModelField},
	},
	{
		code:   "rs",
		title:  "💬 Replies & summaries",
		global: []string{"default_auto_summary_enabled", "show_reply_previews", "default_preview_mode"},
		chat:   []string{"auto_summary_enabled", "preview_mode"},
	},
	{
		code:   "tl",
		title:  "🛠 Tools",
		global: []string{"keep_tool_history", "web_search_enabled", "url_fetch_policy", "image_generation_enabled"},
		chat:   []string{"keep_tool_history", "web_search_enabled", "url_fetch_policy", "image_generation_enabled"},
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

// toolsFieldNotes explains settings whose effect is not obvious from the label.
var toolsFieldNotes = map[string]string{
	"web_search_enabled":       "External search can consume paid provider resources. It applies only while a search backend is configured on the server.",
	"url_fetch_policy":         "Which links the model may open by itself. Known links only means links from users' messages and web search results.",
	"image_generation_enabled": "Image generation is billed per image. It applies only while a generation backend and a generation model are configured.",
	"keep_tool_history":        "Appends completed tool calls to replies while live previews are enabled.",
}

// fieldHidden reports whether a setting has no effect in this deployment or
// scope. Hiding is render-time only: stored values stay untouched.
func (c *Controller) fieldHidden(name string, global, previewsOn bool) bool {
	switch {
	case !global && !previewsOn && previewFieldNames[name]:
		return true
	case name == "image_recognition_model":
		return c.opts.HideImageModel
	case name == "web_search_enabled":
		return c.opts.HideWebSearch
	case name == "image_generation_enabled", name == "image_generation_model":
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
	rows := []ButtonRow{
		{section("pe"), section("md")},
		{section("ia"), section("rs")},
		{section("tl"), b.btn("📝 Prompts ›", VerbPrompts)},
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
		if c.fieldHidden(spec.Name, false, global.ShowReplyPreviews) {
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
	Title       string
	Global      bool
	ChatName    string
	Fields      []SectionField
	EnvDefaults map[string]string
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
	if len(data.Fields) == 0 {
		text.WriteString("\nNo settings are available here right now.\n")
	}

	rows := make([]ButtonRow, 0, len(data.Fields)+1)
	for _, field := range data.Fields {
		code, _ := FieldCode(field.Spec.Name)
		label := field.Spec.Label + ": " + truncateRunes(formatValue(field.Spec, field.Value, data.EnvDefaults), sectionValueRunes)
		if !data.Global {
			if field.Overridden {
				label += " · override"
			} else {
				label += " · global"
			}
		}
		rows = append(rows, ButtonRow{b.btn(label+" ›", VerbField, code)})

		if note := toolsFieldNotes[field.Spec.Name]; note != "" {
			fmt.Fprintf(&text, "\n%s: %s\n", field.Spec.Label, note)
		}
	}
	rows = append(rows, b.footerRow())

	return &Screen{Text: text.String(), Rows: rows}
}

func (c *Controller) sectionData(ctx context.Context, state ScreenState) (SectionData, error) {
	section, ok := sectionByCode(state.Section)
	if !ok {
		return SectionData{}, fmt.Errorf("unknown settings section %q", state.Section)
	}
	values, global, _, err := c.scopeSettings(ctx, state.ChatID)
	if err != nil {
		return SectionData{}, err
	}

	data := SectionData{Title: section.title, Global: state.ChatID == 0, EnvDefaults: c.opts.EnvModelDefaults}
	names := section.global
	if !data.Global {
		names = section.chat
		data.ChatName = c.chatDisplayName(ctx, state.ChatID)
	}
	for _, name := range names {
		setting, found := values[name]
		if !found || c.fieldHidden(name, data.Global, global.ShowReplyPreviews) {
			continue
		}
		data.Fields = append(data.Fields, SectionField{Spec: setting.spec, Value: setting.value, Overridden: setting.overridden})
	}

	return data, nil
}

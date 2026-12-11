package adminui

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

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
		text.WriteString("⚠️ " + adminconfig.WarningNoDecisionModel + "\n")
	}
	if !data.Global {
		writeOverrides(&text, data.SettingOverrides, data.PromptOverrides)
	}

	section := func(code string) Button {
		found, _ := adminconfig.SectionByCode(code)

		return b.btn(found.Title+" ›", VerbSection, code)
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
	data.MissingModel = adminconfig.MissingDecisionModel(data.Profile, values[systemOneModelField].value)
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
		if c.opts.Deployment.FieldHidden(spec.Name, false, global) {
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
	Children []adminconfig.Section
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
		rows = append(rows, ButtonRow{b.btn(child.Title+" ›", VerbSection, child.Code)})
	}
	if len(data.Fields)+len(data.Children) == 0 {
		text.WriteString("\nNo settings are available here right now.\n")
	}
	for _, field := range data.Fields {
		code, _ := FieldCode(field.Spec.Name)
		label := field.Spec.Label + ": " + truncateRunes(adminconfig.DisplayValue(field.Spec, field.Value), sectionValueRunes)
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
	section, ok := adminconfig.SectionByCode(state.Section)
	if !ok {
		return SectionData{}, fmt.Errorf("unknown settings section %q", state.Section)
	}
	if len(section.Children) > 0 {
		data := SectionData{Title: section.Title, Global: state.ChatID == 0}
		if !data.Global {
			data.ChatName = c.chatDisplayName(ctx, state.ChatID)
		}
		for _, code := range section.Children {
			child, _ := adminconfig.SectionByCode(code)
			if child.AvailableIn(data.Global) {
				data.Children = append(data.Children, child)
			}
		}

		return data, nil
	}
	values, global, _, err := c.scopeSettings(ctx, state.ChatID)
	if err != nil {
		return SectionData{}, err
	}

	data := SectionData{Title: section.Title, Global: state.ChatID == 0}
	names := section.Global
	if !data.Global {
		names = section.Chat
		data.ChatName = c.chatDisplayName(ctx, state.ChatID)
	}
	for _, name := range names {
		setting, found := values[name]
		if !found || c.opts.Deployment.FieldHidden(name, data.Global, global) {
			continue
		}
		data.Fields = append(data.Fields, SectionField{Spec: setting.spec, Value: setting.value, Overridden: setting.overridden})
	}
	data.Status = c.opts.Deployment.SectionStatus(section.Code, global)

	return data, nil
}

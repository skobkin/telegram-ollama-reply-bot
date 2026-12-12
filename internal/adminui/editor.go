package adminui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// FieldEditorData feeds a single field editor screen. Values are raw storage
// values; the screen formats them.
type FieldEditorData struct {
	Global   bool
	ChatName string
	Spec     adminconfig.FieldSpec
	// Value is the effective value in the scope; GlobalValue is what an
	// inheriting chat would use, and Overridden marks a chat override.
	Value       string
	GlobalValue string
	Overridden  bool
	// HasDiscovery reports that the backend serving this field's feature can
	// list its models, enabling the picker. Filtering by advertised
	// capabilities is best-effort: a listed model is not guaranteed to serve
	// the feature well, so manual entry stays available and the picker text
	// says so.
	HasDiscovery bool
	// Models is the cached backend list (empty until fetched); ModelPage is
	// the shown 1-based page of that list.
	Models    []string
	ModelPage int
	// Profiles are the custom profile buttons of a profile field's editor;
	// ProfilesOmitted counts those the picker has no room for.
	Profiles        []ProfileChoice
	ProfilesOmitted int
	// Unavailable maps the enum or list options this deployment cannot use
	// to the reason; they are shown but refused.
	Unavailable map[string]string
}

// editorValueRunes bounds one value shown in the editor text, and
// editorButtonRunes one shown on a button.
const (
	editorValueRunes  = 80
	editorButtonRunes = 32
)

func (b screenBuilder) fieldEditor(data FieldEditorData) *Screen {
	format := func(raw string) string { return adminconfig.DisplayValue(data.Spec, raw) }

	var text strings.Builder
	scope := "🌍 Global"
	if !data.Global {
		scope = "💬 " + truncateRunes(data.ChatName, 40)
	}
	fmt.Fprintf(&text, "✎ %s — %s\n\n", data.Spec.Label, scope)
	fmt.Fprintf(&text, "Effective: %s", truncateRunes(format(data.Value), editorValueRunes))
	switch {
	case data.Global:
	case data.Overridden:
		text.WriteString(" (chat override)")
	default:
		text.WriteString(" (inherited from global)")
	}
	text.WriteString("\n")
	if data.Spec.Help != "" {
		fmt.Fprintf(&text, "\n%s\n", data.Spec.Help)
	}
	if constraints := data.Spec.ConstraintsLine(); constraints != "" {
		fmt.Fprintf(&text, "%s\n", constraints)
	}
	optionLabel := func(option adminconfig.EnumOption) string {
		if _, unavailable := data.Unavailable[option.Value]; unavailable {
			return "🚫 " + option.Label
		}

		return option.Label
	}
	for _, option := range data.Spec.Enum {
		if reason, unavailable := data.Unavailable[option.Value]; unavailable {
			fmt.Fprintf(&text, "\n🚫 %s: %s\n", option.Label, reason)
		}
	}

	var rows []ButtonRow
	code, _ := FieldCode(data.Spec.Name)

	// Inheriting is an option like any other, so an override equal to the
	// global value stays distinguishable from inheriting it.
	if !data.Global {
		label := boolMark(!data.Overridden) + " Use global (" + truncateRunes(format(data.GlobalValue), editorButtonRunes) + ")"
		if data.Spec.Kind == adminconfig.KindBoolTriState {
			rows = append(rows, ButtonRow{b.btn(label, VerbValue, code, "inh")})
		} else {
			rows = append(rows, ButtonRow{b.btn(label, VerbClear, code)})
		}
	}
	chosen := func(value string) bool {
		current := data.Value
		if current == "" && adminconfig.IsProfileField(data.Spec.Name) {
			current = string(adminconfig.ProfileNonInteractive)
		}

		return (data.Global || data.Overridden) && current == value
	}

	switch data.Spec.Kind {
	case adminconfig.KindEnum:
		for _, option := range data.Spec.Enum {
			rows = append(rows, ButtonRow{b.btn(boolMark(chosen(option.Value))+" "+optionLabel(option), VerbValue, code, option.Value)})
		}
		rows = append(rows, b.profileButtons(code, data.Profiles, chosen)...)
		if data.ProfilesOmitted > 0 {
			fmt.Fprintf(&text, "\n%d more custom profile(s) are available in the web admin.\n", data.ProfilesOmitted)
		}
	case adminconfig.KindInt, adminconfig.KindDuration, adminconfig.KindByteSize:
		var row ButtonRow
		for _, preset := range data.Spec.Presets {
			row = append(row, b.btn(boolMark(chosen(preset))+" "+data.Spec.FormatValue(preset), VerbValue, code, preset))
		}
		if len(row) > 0 {
			rows = append(rows, row)
		}
		rows = append(rows, ButtonRow{b.btn("✏️ Enter value…", VerbString, code)})
	case adminconfig.KindList:
		rows = append(rows, b.listRows(code, data.Spec, data.Value, optionLabel)...)
	case adminconfig.KindBool, adminconfig.KindBoolTriState:
		rows = append(rows,
			ButtonRow{b.btn(boolMark(chosen("true"))+" On", VerbValue, code, "on")},
			ButtonRow{b.btn(boolMark(chosen("false"))+" Off", VerbValue, code, "off")},
		)
	case adminconfig.KindString:
		input := "✏️ Enter value…"
		if isClearableModelField(data.Spec.Name) {
			input = "✏️ Enter model ID…"
		}
		if data.HasDiscovery {
			if len(data.Models) == 0 {
				rows = append(rows, ButtonRow{b.btn("📋 Backend models", VerbModelList, code)})
			} else {
				text.WriteString("\nBackend-served models (filtered by what the backend advertises — manual entry always works):\n")
				if pages := modelPickerPages(data.Models); pages > 1 {
					fmt.Fprintf(&text, "page %d/%d\n", min(max(data.ModelPage, 1), pages), pages)
				}
				if data.Spec.Name == systemOneModelField && slices.ContainsFunc(data.Models, isRecommendedSystemOneModel) {
					text.WriteString(recommendedNote)
				}
				rows = append(rows, b.modelPickerRows(code, data.Models, data.ModelPage)...)
			}
		}
		rows = append(rows, ButtonRow{b.btn(input, VerbString, code)})
		if data.Global && data.Spec.Clearable && isClearableModelField(data.Spec.Name) && data.Value != "" {
			rows = append(rows, ButtonRow{b.danger(clearLabel(data.Spec.Name), VerbClearGlobal, code)})
		}
	}
	if data.Global && canResetToDefault(data.Spec) && data.Value != data.Spec.Default {
		label := "↺ Reset to default (" + truncateRunes(data.Spec.FormatValue(data.Spec.Default), editorButtonRunes) + ")"
		rows = append(rows, ButtonRow{b.danger(label, VerbClearGlobal, code)})
	}

	rows = append(rows, b.footerRow())

	return &Screen{Text: text.String(), Rows: rows}
}

// canResetToDefault reports whether the editor offers a reset to the
// setting's default: runtime settings always have one.
func canResetToDefault(spec adminconfig.FieldSpec) bool {
	return adminconfig.IsRuntimeField(spec.Name)
}

// listRows renders an ordered list: the chosen entries in their order with
// move buttons, then the remaining options.
func (b screenBuilder) listRows(code string, spec adminconfig.FieldSpec, value string, label func(adminconfig.EnumOption) string) []ButtonRow {
	chosen := splitList(value)
	rows := make([]ButtonRow, 0, len(spec.Enum))
	for _, entry := range chosen {
		option := adminconfig.EnumOption{Value: entry, Label: spec.EnumLabel(entry)}
		rows = append(rows, ButtonRow{
			b.btn("✅ "+label(option), VerbListToggle, code, entry),
			b.btn("▲", VerbListUp, code, entry),
			b.btn("▼", VerbListDown, code, entry),
		})
	}
	for _, option := range spec.Enum {
		if !slices.Contains(chosen, option.Value) {
			rows = append(rows, ButtonRow{b.btn("⬜ "+label(option), VerbListToggle, code, option.Value)})
		}
	}

	return rows
}

// splitList parses a stored list value.
func splitList(value string) []string {
	var entries []string
	for _, entry := range strings.Split(value, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			entries = append(entries, entry)
		}
	}

	return entries
}

// modelPickerPages is the page count of a cached model list.
func modelPickerPages(models []string) int {
	if len(models) == 0 {
		return 0
	}

	return (len(models) + ModelPickerPageSize - 1) / ModelPickerPageSize
}

// modelPickerRows renders one page of the cached backend list as two model
// buttons per row plus pagination; selection carries the list INDEX because
// model IDs overflow the 64-byte callback data limit.
func (b screenBuilder) modelPickerRows(code string, models []string, page int) []ButtonRow {
	pages := modelPickerPages(models)
	page = min(max(page, 1), pages)

	start := (page - 1) * ModelPickerPageSize
	end := min(start+ModelPickerPageSize, len(models))

	rows := make([]ButtonRow, 0, 5)
	for i := start; i < end; i += 2 {
		row := ButtonRow{b.btn(modelButtonLabel(code, models[i]), VerbModelPick, code, strconv.Itoa(i))}
		if i+1 < end {
			row = append(row, b.btn(modelButtonLabel(code, models[i+1]), VerbModelPick, code, strconv.Itoa(i+1)))
		}
		rows = append(rows, row)
	}

	if pages > 1 {
		nav := ButtonRow{}
		if page > 1 {
			nav = append(nav, b.btn("‹ Prev", VerbModelPage, strconv.Itoa(page-1)))
		}
		if page < pages {
			nav = append(nav, b.btn("Next ›", VerbModelPage, strconv.Itoa(page+1)))
		}
		rows = append(rows, nav)
	}

	return rows
}

func isClearableModelField(name string) bool {
	switch name {
	case "chat_model", "summarize_model", "image_recognition_model", "image_generation_model", "systemone_model":
		return true
	default:
		return false
	}
}

func (c *Controller) fieldEditorData(ctx context.Context, state ScreenState) (FieldEditorData, error) {
	spec, err := fieldSpecFor(state.Field, state.ChatID)
	if err != nil {
		return FieldEditorData{}, err
	}

	data := FieldEditorData{
		Global:       state.ChatID == 0,
		Spec:         spec,
		Models:       state.Models,
		ModelPage:    state.Page,
		HasDiscovery: c.discoveryFor(state.Field) != nil,
		Unavailable:  c.opts.Deployment.Unavailable[state.Field],
	}
	data.Profiles, data.ProfilesOmitted = c.profileChoices(state)
	if data.Global {
		settings, err := c.service.Store().GetGlobalSettings(ctx)
		if err != nil {
			return FieldEditorData{}, err
		}
		data.Value = globalSettingsValue(settings, spec)

		return data, nil
	}

	view, err := c.service.EffectiveChatConfig(ctx, state.ChatID)
	if err != nil {
		return FieldEditorData{}, err
	}
	data.ChatName = c.chatDisplayName(ctx, state.ChatID)
	for _, field := range view.Fields {
		if field.Spec.Name == state.Field {
			data.Value = field.Effective
			data.GlobalValue = field.GlobalValue
			data.Overridden = field.Overridden
		}
	}

	return data, nil
}

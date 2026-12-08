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
	EnvDefaults map[string]string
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
}

// editorValueRunes bounds one value shown in the editor text, and
// editorButtonRunes one shown on a button.
const (
	editorValueRunes  = 80
	editorButtonRunes = 32
)

func (b screenBuilder) fieldEditor(data FieldEditorData) *Screen {
	format := func(raw string) string { return formatValue(data.Spec, raw, data.EnvDefaults) }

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
		if current == "" && isProfileField(data.Spec.Name) {
			current = string(adminconfig.ProfileNonInteractive)
		}

		return (data.Global || data.Overridden) && current == value
	}

	switch data.Spec.Kind {
	case adminconfig.KindEnum:
		for _, option := range data.Spec.Enum {
			rows = append(rows, ButtonRow{b.btn(boolMark(chosen(option.Value))+" "+option.Label, VerbValue, code, option.Value)})
		}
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
			label := "↺ Reset to default (" + truncateRunes(defaultName(data.Spec.Name, data.EnvDefaults), editorButtonRunes) + ")"
			rows = append(rows, ButtonRow{b.danger(label, VerbClearGlobal, code)})
		}
	}

	rows = append(rows, b.footerRow())

	return &Screen{Text: text.String(), Rows: rows}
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
		EnvDefaults:  c.opts.EnvModelDefaults,
	}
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

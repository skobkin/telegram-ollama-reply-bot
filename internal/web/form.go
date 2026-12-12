package web

import (
	"slices"
	"strings"
	"unicode"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// fieldAnchor is the element ID of a field's block, also the link target of
// the chat overview.
func fieldAnchor(name string) string { return "f-" + name }

// fieldView is one setting as a form shows it.
type fieldView struct {
	Spec adminconfig.FieldSpec
	// Value is the raw effective value.
	Value string
	// Display is Value as screens show it.
	Display string
	// Before is the stored value the form is rendered from; it travels with
	// the form so a save can tell the field changed meanwhile.
	Before adminconfig.StoredValue
	// Overridden is set for a chat field with its own override.
	Overridden bool
	// Inherited is the global display value of a chat field.
	Inherited string
	// Disabled maps an enum or list option to why it cannot be used here.
	Disabled map[string]string
	// Clearable offers the clear checkbox: unset (global) or use global (chat).
	Clearable bool

	// Global is the scope of the form.
	Global bool
	// Current is what the control holds now, Orig what it held when the page
	// was rendered (they differ on a re-rendered, partly edited form).
	Current, Orig string
	// Clear is the submitted state of the clear checkbox.
	Clear bool
	// Error is the validation message shown next to the control.
	Error string
	// Picker is set on a model field whose backend listed its models: the
	// control is a select over Models instead of a text input.
	Picker bool
	// Models are the model names the backend listed, for the picker.
	Models []string
	// OtherPicked marks a re-rendered picker left on "Other..." with no name.
	OtherPicked bool
	// Ref, when set, replaces the control by a link to the control of the
	// same setting listed earlier on the page.
	Ref, RefSection string
}

// presetView is one preset chip of a number, duration or size control.
type presetView struct {
	// Value is what the chip puts into the input, spelled the way the input
	// shows its own value ("2 MiB").
	Value string
	// Label is the chip text.
	Label string
	// Pressed marks the chip matching the control's current value.
	Pressed bool
}

// sectionView is one block of the form. A sub-hub is a heading without
// fields; its children follow it.
type sectionView struct {
	Section adminconfig.Section
	Fields  []fieldView
	Status  []string
	// Hub marks a heading for a sub-hub.
	Hub bool
}

// Anchor is the element ID of the section.
func (s sectionView) Anchor() string { return "s-" + s.Section.Code }

// Child reports whether the section sits under a sub-hub heading.
func (s sectionView) Child() bool { return s.Section.Parent != "" }

// Icon is the emoji the section title starts with, or "" when it has none.
// The titles are shared with the Telegram menu, so the web view splits the
// emoji off for display instead of changing them.
func (s sectionView) Icon() string {
	icon, _ := splitTitle(s.Section.Title)

	return icon
}

// Label is the section title without its leading emoji.
func (s sectionView) Label() string {
	_, label := splitTitle(s.Section.Title)

	return label
}

// splitTitle separates a leading emoji, the first space-delimited word of a
// title that has no letter or digit in it, from the rest. A title that does
// not start that way comes back whole.
func splitTitle(title string) (icon, label string) {
	head, rest, found := strings.Cut(title, " ")
	if !found || head == "" || strings.TrimSpace(rest) == "" {
		return "", title
	}

	for _, r := range head {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsPunct(r) {
			return "", title
		}
	}

	return head, strings.TrimSpace(rest)
}

// buildSections lays the settings catalogue out as a form: leaf sections in
// catalogue order, fields hidden in this deployment skipped, sub-hubs
// flattened into a heading followed by their children. values supplies each
// field's state by name (a field missing from it is skipped); specs, scope
// flags and deployment-dependent parts are filled in here. A field listed in
// several sections gets its control in the first one only: later ones carry a
// link to it.
func buildSections(global bool, values map[string]fieldView, settings adminconfig.GlobalSettings, d adminconfig.Deployment) []sectionView {
	specs := map[string]adminconfig.FieldSpec{}

	specList := adminconfig.ChatFieldSpecs()
	if global {
		specList = adminconfig.GlobalFieldSpecs()
	}

	for _, spec := range specList {
		specs[spec.Name] = spec
	}

	all := adminconfig.Sections()
	byCode := make(map[string]adminconfig.Section, len(all))

	for _, sec := range all {
		byCode[sec.Code] = sec
	}

	firstSection := map[string]adminconfig.Section{}

	leaf := func(sec adminconfig.Section) (sectionView, bool) {
		names := sec.Chat
		if global {
			names = sec.Global
		}

		view := sectionView{Section: sec, Status: d.SectionStatus(sec.Code, settings)}

		for _, name := range names {
			spec, ok := specs[name]
			if !ok || d.FieldHidden(name, global, settings) {
				continue
			}

			if first, listed := firstSection[name]; listed {
				view.Fields = append(view.Fields, fieldView{
					Spec: spec, Global: global, Ref: fieldAnchor(name), RefSection: first.Title,
				})

				continue
			}

			fv, ok := values[name]
			if !ok {
				continue
			}

			firstSection[name] = sec
			view.Fields = append(view.Fields, completeField(fv, spec, global, d))
		}

		return view, len(view.Fields) > 0
	}

	var out []sectionView

	for _, sec := range all {
		if sec.Parent != "" || !sec.AvailableIn(global) {
			continue
		}

		if len(sec.Children) == 0 {
			if view, ok := leaf(sec); ok {
				out = append(out, view)
			}

			continue
		}

		var children []sectionView

		for _, code := range sec.Children {
			if child, ok := byCode[code]; ok && child.AvailableIn(global) {
				if view, ok := leaf(child); ok {
					children = append(children, view)
				}
			}
		}

		if len(children) > 0 {
			out = append(out, sectionView{Section: sec, Hub: true})
			out = append(out, children...)
		}
	}

	return out
}

// completeField fills in what comes from the catalogue and the deployment.
func completeField(fv fieldView, spec adminconfig.FieldSpec, global bool, d adminconfig.Deployment) fieldView {
	fv.Spec = spec
	fv.Global = global
	fv.Clearable = spec.Clearable
	fv.Disabled = nil

	if !global {
		fv.Clearable = spec.Kind != adminconfig.KindBoolTriState
	}

	if reasons := d.Unavailable[spec.Name]; len(reasons) > 0 {
		fv.Disabled = make(map[string]string, len(reasons))
		for option, reason := range reasons {
			fv.Disabled[option] = reason
		}
	}

	if fv.Display == "" {
		fv.Display = adminconfig.DisplayValue(spec, fv.Value)
	}

	fv.Current = controlValue(fv)
	fv.Orig = fv.Current

	return fv
}

// controlValue is what a field's control holds for its state.
func controlValue(fv fieldView) string {
	switch {
	case fv.Spec.Kind == adminconfig.KindBoolTriState && !fv.Overridden:
		return inheritValue
	case isModelField(fv.Spec) && !fv.Global && !fv.Overridden:
		// A chat model control starts on "use the global value", so choosing
		// the global model explicitly still creates an override.
		return ""
	case fv.Spec.Kind == adminconfig.KindEnum && fv.Value == "" && adminconfig.IsProfileField(fv.Spec.Name):
		// An empty profile means non-interactive everywhere.
		return string(adminconfig.ProfileNonInteractive)
	case fv.Spec.Kind == adminconfig.KindByteSize || fv.Spec.Kind == adminconfig.KindDuration:
		return readableInput(fv.Spec, fv.Value)
	default:
		return fv.Value
	}
}

// readableInput is a size or duration the way an admin reads it ("2 MiB"),
// as long as the field reads it back to the same stored value; otherwise (a
// zero shown as "Off", a size with many decimals) the stored form.
func readableInput(spec adminconfig.FieldSpec, raw string) string {
	shown := spec.FormatValue(raw)

	if stored, err := spec.ParseAndValidate(shown); err != nil || stored != raw {
		return raw
	}

	return shown
}

// ClearNoop reports whether clearing the field would change nothing (it has
// no value or override), for the page script.
func (f fieldView) ClearNoop() bool {
	if f.Global {
		return f.Before.Value == ""
	}

	return !f.Before.Set
}

// globalFieldValues is the state of every global field of the settings.
func globalFieldValues(settings adminconfig.GlobalSettings) map[string]fieldView {
	specs := adminconfig.GlobalFieldSpecs()
	values := make(map[string]fieldView, len(specs))

	for _, spec := range specs {
		raw := adminconfig.GlobalFieldValue(settings, spec.Name)
		values[spec.Name] = fieldView{
			Spec:    spec,
			Value:   raw,
			Display: adminconfig.DisplayValue(spec, raw),
			Before:  adminconfig.StoredValue{Set: true, Value: raw},
		}
	}

	return values
}

// control names which control template renders the field.
func (f fieldView) Control() string {
	switch f.Spec.Kind {
	case adminconfig.KindBool:
		return "bool"
	case adminconfig.KindBoolTriState:
		return "tristate"
	case adminconfig.KindEnum:
		return "select"
	case adminconfig.KindList:
		return "list"
	case adminconfig.KindString:
		if f.Spec.Multiline {
			return "text"
		}

		if f.Picker {
			return "model"
		}

		return "string"
	case adminconfig.KindInt:
		return "number"
	case adminconfig.KindDuration, adminconfig.KindByteSize:
		return "string"
	default:
		return "string"
	}
}

// wideStringLen is the MaxLen above which a text control gets the full
// column: a long value (a user agent, instructions) must not be cut off.
const wideStringLen = 256

// Width names the size class of the control: "short" for a number, duration
// or size (a few characters), "wide" for a text that may be long, "" for the
// default width.
func (f fieldView) Width() string {
	switch f.Spec.Kind {
	case adminconfig.KindInt, adminconfig.KindDuration, adminconfig.KindByteSize:
		return "short"
	case adminconfig.KindString:
		if f.Spec.MaxLen > wideStringLen {
			return "wide"
		}
	default:
	}

	return ""
}

// Presets are the preset chips of a number, duration or size control, in the
// order of the catalogue; the one equal to the current value is pressed.
func (f fieldView) Presets() []presetView {
	switch f.Spec.Kind {
	case adminconfig.KindInt, adminconfig.KindDuration, adminconfig.KindByteSize:
	default:
		return nil
	}

	current := canonical(f.Spec, f.Current)
	views := make([]presetView, 0, len(f.Spec.Presets))

	for _, preset := range f.Spec.Presets {
		label := f.Spec.FormatValue(preset)
		if f.Spec.Kind == adminconfig.KindInt {
			// The unit is the control's suffix, not part of every chip.
			label = preset
		}

		views = append(views, presetView{
			Value:   readableInput(f.Spec, preset),
			Label:   label,
			Pressed: canonical(f.Spec, preset) == current,
		})
	}

	return views
}

// Labelable reports whether the field's control is one element its label can
// point at; a group of inputs (a checklist, the tri-state segments) is named
// by aria-labelledby instead.
func (f fieldView) Labelable() bool {
	switch f.Control() {
	case "list", "tristate":
		return false
	default:
		return true
	}
}

// ModelFallback reports whether a model field shows a plain text input
// because the model list is unavailable.
func (f fieldView) ModelFallback() bool { return isModelField(f.Spec) && !f.Picker }

// Anchor is the element ID of the field's block.
func (f fieldView) Anchor() string { return fieldAnchor(f.Spec.Name) }

// Checked reports whether a bool control is on.
func (f fieldView) Checked() bool { return f.Current == "true" }

// Hint is the constraints line, or the default of kinds that have none.
func (f fieldView) Hint() string {
	if line := f.Spec.ConstraintsLine(); line != "" {
		return line
	}

	if f.Spec.Default != "" {
		return "Default " + adminconfig.DisplayValue(f.Spec, f.Spec.Default)
	}

	return ""
}

// Meta is the compact line under the control: the constraints (or default)
// and, in a chat, the global value the field inherits.
func (f fieldView) Meta() []string {
	var parts []string

	if hint := f.Hint(); hint != "" {
		parts = append(parts, hint)
	}

	if !f.Global && !f.Overridden && f.Inherited != "" {
		parts = append(parts, "Global value: "+f.Inherited)
	}

	return parts
}

// optionView is one choice of a select or one entry of a list field's
// allowed values.
type optionView struct {
	Value, Label, Reason string
	Selected, Disabled   bool
	// Pos is a list row's 1-based place on the page, the initial value of
	// its position select.
	Pos int
}

// ModelOptions are the choices of a model picker: the unset choice, the
// backend's models, the current value when the backend does not list it, and
// "Other...", which takes a name typed next to the picker.
func (f fieldView) ModelOptions() []optionView {
	unset := "(not set)"

	if !f.Global {
		unset = "Use the global value"

		switch f.Inherited {
		case "":
		case adminconfig.UnsetValue:
			unset += " (not set)"
		default:
			unset += " (" + f.Inherited + ")"
		}
	}

	// A reserved value can still be stored by other means (the Telegram menu);
	// it is never offered as a model, and the form shows it as "not set".
	current := f.Current
	if reservedModel(strings.TrimSpace(current)) != "" {
		current = ""
	}

	options := []optionView{{Value: unsetChoice, Label: unset, Selected: current == "" && !f.OtherPicked}}
	listed := make([]string, 0, len(f.Models))

	for _, model := range f.Models {
		if model == "" || slices.Contains(listed, model) {
			continue
		}

		listed = append(listed, model)
		options = append(options, optionView{Value: model, Label: model, Selected: model == current})
	}

	if current != "" && !slices.Contains(listed, current) {
		options = append(options, optionView{Value: current, Label: current + " (not in the backend's list)", Selected: true})
	}

	return append(options, optionView{Value: otherChoice, Label: "Other…", Selected: f.OtherPicked})
}

// Options are the choices of a select control. An option this deployment
// cannot use is disabled and says why, unless it is the one currently
// selected (it then stays submittable as it is).
func (f fieldView) Options() []optionView {
	if f.Spec.Kind == adminconfig.KindBoolTriState {
		inherit := "Inherit"
		if f.Inherited != "" {
			inherit += " (" + f.Inherited + ")"
		}

		return []optionView{
			{Value: inheritValue, Label: inherit, Selected: f.Current == inheritValue},
			{Value: "true", Label: "On", Selected: f.Current == "true"},
			{Value: "false", Label: "Off", Selected: f.Current == "false"},
		}
	}

	enum := f.Spec.Enum
	if adminconfig.IsProfileField(f.Spec.Name) {
		// The built-in profiles, then the custom ones by name (#163).
		enum = adminconfig.ProfileEnumOptions()
	}

	options := make([]optionView, 0, len(enum)+1)
	found := false

	for _, option := range enum {
		view := optionView{Value: option.Value, Label: option.Label, Selected: option.Value == f.Current}
		found = found || view.Selected

		if reason, unavailable := f.Disabled[option.Value]; unavailable {
			view.Reason = reason
			view.Label += " (unavailable: " + reason + ")"
			view.Disabled = !view.Selected
		}

		options = append(options, view)
	}

	if !found {
		// A stored value outside the catalogue stays visible and unchanged.
		label := f.Spec.EnumLabel(f.Current)
		if label == "" {
			label = adminconfig.UnsetValue
		}

		options = slices.Insert(options, 0, optionView{Value: f.Current, Label: label, Selected: true})
	}

	return options
}

// Choices are the rows of a list field's checklist: the selected entries in
// their current order, then the other entries the catalogue offers. An entry
// outside the catalogue is kept as a selected row labelled with its value, so
// a stored value is never dropped silently. An option this deployment cannot
// use carries the reason, and is disabled unless it is selected (it then
// stays submittable as it is).
func (f fieldView) Choices() []optionView {
	choices := make([]optionView, 0, len(f.Spec.Enum))

	add := func(value string, selected bool) {
		view := optionView{Value: value, Label: f.Spec.EnumLabel(value), Selected: selected, Pos: len(choices) + 1}
		if reason, unavailable := f.Disabled[value]; unavailable {
			view.Reason = reason
			view.Disabled = !selected
		}

		choices = append(choices, view)
	}

	current := splitEntries(f.Current)

	for i, entry := range current {
		if !slices.Contains(current[:i], entry) {
			add(entry, true)
		}
	}

	for _, option := range f.Spec.Enum {
		if !slices.Contains(current, option.Value) {
			add(option.Value, false)
		}
	}

	return choices
}

// Positions are the values of a list row's position select: 1..N for N rows.
func (f fieldView) Positions() []int {
	positions := make([]int, len(f.Choices()))
	for i := range positions {
		positions[i] = i + 1
	}

	return positions
}

// splitEntries splits a list value on commas and line breaks.
func splitEntries(raw string) []string {
	var entries []string

	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		if entry := strings.TrimSpace(part); entry != "" {
			entries = append(entries, entry)
		}
	}

	return entries
}

// normalizeInput brings a submitted value to the form the services read: a
// list field's entries (separated by commas or line breaks) are joined with
// commas.
func normalizeInput(spec adminconfig.FieldSpec, raw string) string {
	if spec.Kind == adminconfig.KindList {
		return strings.Join(splitEntries(raw), ",")
	}

	return raw
}

// canonical is the storage form of an input, or the trimmed input when it
// does not validate, so two spellings of one value compare equal.
func canonical(spec adminconfig.FieldSpec, raw string) string {
	value, err := spec.ParseAndValidate(normalizeInput(spec, raw))
	if err != nil {
		return strings.TrimSpace(raw)
	}

	return value
}

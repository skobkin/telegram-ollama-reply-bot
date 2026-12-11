package web

import (
	"slices"
	"strings"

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
	// Suggestions feed the control's datalist.
	Suggestions []suggestion
	// Ref, when set, replaces the control by a link to the control of the
	// same setting listed earlier on the page.
	Ref, RefSection string
}

// suggestion is one datalist entry.
type suggestion struct{ Value, Label string }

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

	switch spec.Kind {
	case adminconfig.KindInt, adminconfig.KindDuration, adminconfig.KindByteSize:
		for _, preset := range spec.Presets {
			fv.Suggestions = append(fv.Suggestions, suggestion{Value: preset, Label: spec.FormatValue(preset)})
		}
	default:
	}

	return fv
}

// controlValue is what a field's control holds for its state.
func controlValue(fv fieldView) string {
	switch {
	case fv.Spec.Kind == adminconfig.KindBoolTriState && !fv.Overridden:
		return inheritValue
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
	case adminconfig.KindBoolTriState, adminconfig.KindEnum:
		return "select"
	case adminconfig.KindList:
		return "list"
	case adminconfig.KindString:
		if f.Spec.Multiline {
			return "text"
		}

		return "string"
	case adminconfig.KindInt, adminconfig.KindDuration, adminconfig.KindByteSize:
		return "string"
	default:
		return "string"
	}
}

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

// Lines is a list field's entries, one per line, for the textarea.
func (f fieldView) Lines() string {
	return strings.Join(splitEntries(f.Current), "\n")
}

// optionView is one choice of a select or one entry of a list field's
// allowed values.
type optionView struct {
	Value, Label, Reason string
	Selected, Disabled   bool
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

	options := make([]optionView, 0, len(f.Spec.Enum)+1)
	found := false

	for _, option := range f.Spec.Enum {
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
		label := f.Current
		if label == "" {
			label = adminconfig.UnsetValue
		}

		options = slices.Insert(options, 0, optionView{Value: f.Current, Label: label, Selected: true})
	}

	return options
}

// Choices are the entries a list field accepts, with the reason one is
// unavailable.
func (f fieldView) Choices() []optionView {
	current := splitEntries(f.Current)
	choices := make([]optionView, 0, len(f.Spec.Enum))

	for _, option := range f.Spec.Enum {
		view := optionView{Value: option.Value, Label: option.Label, Selected: slices.Contains(current, option.Value)}
		if reason, unavailable := f.Disabled[option.Value]; unavailable {
			view.Reason, view.Disabled = reason, true
		}

		choices = append(choices, view)
	}

	return choices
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

// normalizeInput brings a submitted value to the form the services read:
// list fields arrive one entry per line.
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

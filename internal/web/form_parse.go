package web

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// Names of the form fields a settings form posts, per setting <field>:
//
//	f.<field>        the control's value (a bool posts "false" then "true")
//	orig.<field>     the control's value as rendered, to tell what was edited
//	before.<field>   the stored value the page was rendered from
//	beforeset.<field> "1" when a chat override existed (chat scope only)
//	clear.<field>    checkbox: unset the global value / use the global value
//
// A list field is the exception to f.<field>: its checklist posts
//
//	fl.<field>             "1", so an all-unchecked list is still a post
//	fl.<field>.on          the value of every checked row, in page order
//	fl.<field>.pos.<value> the position select of every row (1..N)
//
// and listValue folds them into the comma-separated value. The review page
// posts a list back as plain f.<field> (the folded value), which is read too.
const (
	inputPrefix     = "f."
	origPrefix      = "orig."
	beforePrefix    = "before."
	beforeSetPrefix = "beforeset."
	clearPrefix     = "clear."

	// inheritValue is the tri-state control's "no override" choice.
	inheritValue = "inherit"
)

// A model field's picker posts f.<field> as a model name or one of two
// reserved choices, and fo.<field> (always, even empty) as the name typed for
// "Other...". The reserved values are never a model name: they cannot be
// stored, and they only mean something when fo.<field> was posted too.
const (
	otherPrefix = "fo."
	unsetChoice = "__unset__"
	otherChoice = "__other__"
)

// isModelField reports whether a setting names a model, which gets a picker
// when the backend lists models.
func isModelField(spec adminconfig.FieldSpec) bool {
	return spec.Kind == adminconfig.KindString && strings.HasSuffix(spec.Name, "_model")
}

// errMalformedForm marks a submission that lacks what the form renders.
var errMalformedForm = errors.New("the form is incomplete")

// fieldsOf flattens the views into the form's own fields (no link-only ones).
func fieldsOf(views []sectionView) []*fieldView {
	var fields []*fieldView

	for i := range views {
		for j := range views[i].Fields {
			if f := &views[i].Fields[j]; f.Ref == "" {
				fields = append(fields, f)
			}
		}
	}

	return fields
}

// readForm parses the posted form and brings the line breaks of every value
// the settings form posts to LF: browsers submit CRLF, while stored values
// (and the baseline compared against them) use LF. It is idempotent.
func readForm(r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return fmt.Errorf("%w: %w", errMalformedForm, err)
	}

	for key, values := range r.PostForm {
		if !strings.HasPrefix(key, inputPrefix) && !strings.HasPrefix(key, beforePrefix) && !strings.HasPrefix(key, origPrefix) {
			continue
		}

		for i, value := range values {
			if strings.Contains(value, "\r") {
				values[i] = strings.ReplaceAll(strings.ReplaceAll(value, "\r\n", "\n"), "\r", "\n")
			}
		}
	}

	return nil
}

// lastValue is the last posted value of a key: a bool control posts a "false"
// fallback before its checkbox.
func lastValue(values []string) string {
	if len(values) == 0 {
		return ""
	}

	return values[len(values)-1]
}

// listPrefix starts the names a list field's checklist posts.
const listPrefix = "fl."

// listValue folds a posted checklist into the list's comma-separated value:
// the checked options ordered by their position select, ties (and unreadable
// positions, which sort last) in the order the options were posted, which is
// the order of the rows on the page. posted is false when the form carries no
// checklist for the field.
func listValue(form url.Values, name string) (value string, posted bool) {
	if _, ok := form[listPrefix+name]; !ok {
		return "", false
	}

	type row struct {
		option string
		pos    int
	}

	var rows []row

	seen := map[string]bool{}

	for _, option := range form[listPrefix+name+".on"] {
		if option = strings.TrimSpace(option); option == "" || seen[option] {
			continue
		}

		seen[option] = true

		pos := math.MaxInt
		if n, err := strconv.Atoi(strings.TrimSpace(form.Get(listPrefix + name + ".pos." + option))); err == nil && n > 0 {
			pos = n
		}

		rows = append(rows, row{option: option, pos: pos})
	}

	slices.SortStableFunc(rows, func(a, b row) int { return cmp.Compare(a.pos, b.pos) })

	options := make([]string, len(rows))
	for i, r := range rows {
		options[i] = r.option
	}

	return strings.Join(options, ","), true
}

// postedInput is a field's posted control value and whether it was posted at
// all: the folded checklist of a list field, else the last f.<field> value.
func postedInput(form url.Values, f *fieldView) (string, bool) {
	name := f.Spec.Name

	if f.Spec.Kind == adminconfig.KindList {
		if value, ok := listValue(form, name); ok {
			return value, true
		}
	}

	values, ok := form[inputPrefix+name]
	if !ok {
		return "", false
	}

	input := lastValue(values)
	// The picker always posts fo.<field> next to f.<field>; the plain text
	// input shown when no model list is available does not. Only a posted
	// picker has reserved choices, so one typed into the text input stays a
	// (refused) model name instead of silently clearing or prompting.
	if _, picker := form[otherPrefix+name]; picker && isModelField(f.Spec) {
		input = pickedModel(form, name, input)
	}

	return input, true
}

// pickedModel resolves what a model picker posted into the model name it
// stands for: the unset choice is the empty value (which clears), "Other..."
// is the name typed next to it. "Other..." with no name stays the otherChoice
// marker, which validateChanges reports. Anything else is a model name as is.
func pickedModel(form url.Values, name, posted string) string {
	switch strings.TrimSpace(posted) {
	case unsetChoice:
		return ""
	case otherChoice:
		if typed := strings.TrimSpace(form.Get(otherPrefix + name)); typed != "" {
			return typed
		}

		return otherChoice
	default:
		return posted
	}
}

// postedBefore reads the stored value the form was rendered from.
func postedBefore(r *http.Request, name string, global bool) (adminconfig.StoredValue, error) {
	values, ok := r.PostForm[beforePrefix+name]
	if !ok {
		return adminconfig.StoredValue{}, fmt.Errorf("%w: no baseline for %s", errMalformedForm, name)
	}

	before := adminconfig.StoredValue{Set: true, Value: lastValue(values)}
	if !global {
		before.Set = r.PostForm.Get(beforeSetPrefix+name) == "1"
		if !before.Set {
			before.Value = ""
		}
	}

	return before, nil
}

// parseChanges reads a posted settings form and returns the fields whose
// control differs from what was rendered, in form order. A control that was
// not posted, or posted as rendered, is no change. Clearing (the checkbox, an
// emptied clearable text, or a tri-state "inherit") yields a Clear change. The
// stored value the page was rendered from rides along as Before, so the save
// can refuse a field changed meanwhile. The error means the submission is not
// a form this page rendered.
func parseChanges(r *http.Request, views []sectionView, global bool) ([]adminconfig.SettingChange, error) {
	if err := readForm(r); err != nil {
		return nil, err
	}

	var changes []adminconfig.SettingChange

	for _, f := range fieldsOf(views) {
		name := f.Spec.Name
		input, posted := postedInput(r.PostForm, f)
		clearChecked := r.PostForm.Get(clearPrefix+name) != ""

		if !posted && !clearChecked {
			continue
		}

		before, err := postedBefore(r, name, global)
		if err != nil {
			return nil, err
		}

		change := adminconfig.SettingChange{Field: name, Before: before}

		if clearChecked {
			if clearIsNoop(before, global) {
				continue
			}

			change.Clear = true
			changes = append(changes, change)

			continue
		}

		raw := normalizeInput(f.Spec, input)

		orig, hasOrig := r.PostForm[origPrefix+name]
		if !hasOrig {
			return nil, fmt.Errorf("%w: no rendered value for %s", errMalformedForm, name)
		}

		if canonical(f.Spec, raw) == canonical(f.Spec, lastValue(orig)) {
			continue
		}

		if emptiesField(*f, raw) {
			if clearIsNoop(before, global) {
				continue
			}

			change.Clear = true
			changes = append(changes, change)

			continue
		}

		if stored, err := f.Spec.ParseAndValidate(raw); err == nil && sameAsBefore(stored, before, global) {
			continue
		}

		change.Value = raw
		changes = append(changes, change)
	}

	return changes, nil
}

// emptiesField reports whether an input unsets the field: "inherit" on a
// tri-state, or a blank value where blank means unset. In the global scope
// that is a blank clearable text. In the chat scope a blank value means "use
// the global value" for every kind except the booleans, which have their own
// controls.
func emptiesField(f fieldView, raw string) bool {
	switch {
	case f.Spec.Kind == adminconfig.KindBoolTriState:
		return raw == inheritValue
	case f.Spec.Kind == adminconfig.KindBool:
		return false
	case !f.Global:
		return strings.TrimSpace(raw) == ""
	default:
		return f.Spec.Kind == adminconfig.KindString && f.Clearable && strings.TrimSpace(raw) == ""
	}
}

// clearIsNoop reports whether there is nothing to clear.
func clearIsNoop(before adminconfig.StoredValue, global bool) bool {
	if global {
		return before.Value == ""
	}

	return !before.Set
}

func sameAsBefore(stored string, before adminconfig.StoredValue, global bool) bool {
	return (global || before.Set) && stored == before.Value
}

// overlaySubmitted puts a posted form back on the views, for a re-render that
// keeps the admin's edits: the controls show what was posted, and the
// rendered baseline (not the current store) stays the reference, so a field
// changed meanwhile is still caught at save. Fields the form did not post
// keep their stored state.
func overlaySubmitted(r *http.Request, views []sectionView) {
	if err := readForm(r); err != nil {
		return
	}

	for _, f := range fieldsOf(views) {
		name := f.Spec.Name
		input, posted := postedInput(r.PostForm, f)
		f.Clear = r.PostForm.Get(clearPrefix+name) != ""

		if !posted && !f.Clear {
			continue
		}

		if before, err := postedBefore(r, name, f.Global); err == nil {
			f.Before = before
		}

		if orig, ok := r.PostForm[origPrefix+name]; ok {
			f.Orig = lastValue(orig)
		}

		if posted {
			f.Current = normalizeInput(f.Spec, input)

			if f.Spec.Kind == adminconfig.KindBoolTriState && f.Current == "" {
				// A tri-state clear has no control value of its own: the
				// choice it stands for is inherit.
				f.Current = inheritValue
			}

			if input == otherChoice && isModelField(f.Spec) {
				// "Other..." without a name: keep the picker there.
				f.Current, f.OtherPicked = "", true
			}
		}
	}
}

// validateChanges checks every change the way a save will and returns the
// failure text by field. Besides the value rules it refuses an option this
// deployment cannot use, and a clear of a field with no unset state.
func validateChanges(views []sectionView, changes []adminconfig.SettingChange) map[string]string {
	byName := map[string]*fieldView{}
	for _, f := range fieldsOf(views) {
		byName[f.Spec.Name] = f
	}

	failures := map[string]string{}

	for _, change := range changes {
		f, ok := byName[change.Field]
		if !ok {
			failures[change.Field] = "This setting is not part of the form."

			continue
		}

		if change.Clear {
			if f.Global && !f.Clearable {
				failures[change.Field] = "This setting cannot be cleared."
			}

			continue
		}

		if isModelField(f.Spec) {
			if reason := reservedModel(strings.TrimSpace(change.Value)); reason != "" {
				failures[change.Field] = reason

				continue
			}
		}

		value, err := f.Spec.ParseAndValidate(change.Value)
		if err != nil {
			failures[change.Field] = strings.TrimPrefix(err.Error(), "field "+change.Field+": ")

			continue
		}

		if reason := unavailableReason(*f, value, change.Before.Value); reason != "" {
			failures[change.Field] = reason
		}
	}

	return failures
}

// reservedModel explains why a value is one of the picker's reserved choices,
// which are never a model name, or is "" for any other value.
func reservedModel(value string) string {
	switch value {
	case otherChoice:
		return "Enter a model name."
	case unsetChoice:
		return "This name is reserved; enter another model name."
	default:
		return ""
	}
}

// unavailableReason explains why a validated value newly uses an option this
// deployment cannot offer, or is "" when it is usable. A list that already
// holds an unavailable entry (as stored, or as the form rendered it) may keep
// it and be reordered or shortened: only adding one is refused, as in the
// Telegram menu.
func unavailableReason(f fieldView, value, stored string) string {
	var entries, existing []string

	switch f.Spec.Kind {
	case adminconfig.KindEnum:
		entries = []string{value}
	case adminconfig.KindList:
		entries = splitEntries(value)
		existing = append(splitEntries(stored), splitEntries(f.Orig)...)
	default:
		return ""
	}

	for _, entry := range entries {
		if slices.Contains(existing, entry) {
			continue
		}

		if reason, unavailable := f.Disabled[entry]; unavailable {
			return fmt.Sprintf("%s is unavailable: %s.", f.Spec.EnumLabel(entry), reason)
		}
	}

	return ""
}

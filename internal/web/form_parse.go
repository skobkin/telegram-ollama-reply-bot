package web

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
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
const (
	inputPrefix     = "f."
	origPrefix      = "orig."
	beforePrefix    = "before."
	beforeSetPrefix = "beforeset."
	clearPrefix     = "clear."

	// inheritValue is the tri-state select's "no override" choice.
	inheritValue = "inherit"
)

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
		values, posted := r.PostForm[inputPrefix+name]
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

		raw := normalizeInput(f.Spec, lastValue(values))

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
		values, posted := r.PostForm[inputPrefix+name]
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
			f.Current = normalizeInput(f.Spec, lastValue(values))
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

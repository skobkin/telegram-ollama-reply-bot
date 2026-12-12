package adminconfig

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// StoredValue is a stored field value as a page was rendered from it. A global
// field always has a value: Set is ignored for the global scope and only Value
// is compared. A chat field is Set when the chat has an override; Value is
// then the override.
type StoredValue struct {
	Set   bool
	Value string
}

// SettingChange is one requested change of a review & save batch. Value is
// raw UI input and is ignored when Clear is set. Clear on a global field has
// ClearGlobalSetting semantics (only Clearable fields); on a chat field it
// removes the override ("use global"). Before is the stored value the page was
// rendered from; a batch is refused when the current value differs (for a
// global field only Before.Value counts, Before.Set is ignored).
type SettingChange struct {
	Field  string
	Clear  bool
	Value  string
	Before StoredValue
}

// StoredChange is a validated change handed to the store. Value is already
// parsed; chatID == 0 in Store.ApplySettingChanges means the global scope.
// When Clear is set, Value is always empty: stores must not read it.
type StoredChange struct {
	Field string
	Clear bool
	Value string
}

// FieldErrors maps field names to validation failures of a batch. Nothing was
// written when a batch returns it.
type FieldErrors map[string]error

// Error lists the failing fields in name order.
func (e FieldErrors) Error() string {
	fields := make([]string, 0, len(e))
	for field := range e {
		fields = append(fields, field)
	}
	sort.Strings(fields)

	parts := make([]string, 0, len(fields))
	for _, field := range fields {
		parts = append(parts, field+": "+e[field].Error())
	}

	return "invalid settings: " + strings.Join(parts, "; ")
}

// StaleFieldsError reports fields whose current stored value differs from the
// one the page was rendered from, because another admin or the Telegram menu
// changed them meanwhile. Nothing was written.
type StaleFieldsError struct {
	Fields []string
}

func (e *StaleFieldsError) Error() string {
	return "settings changed since they were loaded: " + strings.Join(e.Fields, ", ")
}

// ApplyGlobalChanges validates and stores a batch of global setting changes
// atomically, then fires the global change hook once per changed field. It is
// all-or-nothing: any invalid change (FieldErrors) or any field changed since
// the page was rendered (*StaleFieldsError) writes nothing. A change whose
// value equals the current stored value is skipped: it is neither written nor
// notified, and a batch of only such changes does not call the store.
func (s *Service) ApplyGlobalChanges(ctx context.Context, changes []SettingChange, actorID int64) error {
	if len(changes) == 0 {
		return nil
	}

	stored, err := parseBatch(changes, GlobalFieldSpecs(), true, "global")
	if err != nil {
		return err
	}

	applied, err := s.applyLocked(ctx, 0, changes, stored, actorID)
	if err != nil {
		return err
	}

	for _, change := range applied {
		s.notifyGlobalChanged(ctx, change.Field, change.Value, actorID)
	}

	return nil
}

// ApplyChatChanges is ApplyGlobalChanges for one chat's overrides. It fires
// no global hook. A set equal to the current override, or a clear when the
// chat has no override, is skipped like an unchanged global value. chatID must
// not be 0, which the store reads as the global scope.
func (s *Service) ApplyChatChanges(ctx context.Context, chatID int64, changes []SettingChange, actorID int64) error {
	if chatID == 0 {
		return errors.New("chat settings need a chat id")
	}
	if len(changes) == 0 {
		return nil
	}

	stored, err := parseBatch(changes, ChatFieldSpecs(), false, "chat")
	if err != nil {
		return err
	}

	_, err = s.applyLocked(ctx, chatID, changes, stored, actorID)

	return err
}

// applyLocked checks the Before values against the store and writes the
// changes that differ from the stored values, under the service write mutex,
// so single-field writes serialize with it. It returns the written changes.
func (s *Service) applyLocked(ctx context.Context, chatID int64, changes []SettingChange, stored []StoredChange, actorID int64) ([]StoredChange, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	current, err := s.currentStoredValues(ctx, chatID)
	if err != nil {
		return nil, err
	}

	var stale []string
	for _, change := range changes {
		if !sameStoredValue(current(change.Field), change.Before, chatID == 0) {
			stale = append(stale, change.Field)
		}
	}
	if len(stale) > 0 {
		return nil, &StaleFieldsError{Fields: stale}
	}

	var applied []StoredChange
	for _, change := range stored {
		if !unchangedStoredValue(current(change.Field), change) {
			applied = append(applied, change)
		}
	}
	if len(applied) == 0 {
		return nil, nil
	}
	if err := s.checkAppliedProfiles(ctx, applied); err != nil {
		return nil, err
	}

	if err := s.store.ApplySettingChanges(ctx, chatID, applied, actorID); err != nil {
		return nil, err
	}
	s.recordAppliedChanges(ctx, chatID, applied, current, actorID)

	return applied, nil
}

// recordAppliedChanges records one event per written change, with the value
// each replaced.
func (s *Service) recordAppliedChanges(ctx context.Context, chatID int64, applied []StoredChange, current func(field string) StoredValue, actorID int64) {
	if s.auditor == nil {
		return
	}

	specs := GlobalFieldSpecs()
	if chatID != 0 {
		specs = ChatFieldSpecs()
	}
	byName := make(map[string]FieldSpec, len(specs))
	for _, spec := range specs {
		byName[spec.Name] = spec
	}

	for _, change := range applied {
		s.recordAudit(ctx, actorID, auditSettingChange(chatID, byName[change.Field], change.Clear, current(change.Field).Value, change.Value))
	}
}

// unchangedStoredValue reports whether writing the change would leave the
// stored value as it is. Clearing a global field stores the empty value.
func unchangedStoredValue(current StoredValue, change StoredChange) bool {
	if change.Clear {
		return !current.Set || current.Value == ""
	}

	return current.Set && current.Value == change.Value
}

// currentStoredValues reads the scope once and returns a lookup of the stored
// value of a field.
func (s *Service) currentStoredValues(ctx context.Context, chatID int64) (func(field string) StoredValue, error) {
	if chatID == 0 {
		global, err := s.store.GetGlobalSettings(ctx)
		if err != nil {
			return nil, err
		}

		return func(field string) StoredValue {
			return StoredValue{Set: true, Value: GlobalFieldValue(global, field)}
		}, nil
	}

	chat, found, err := s.store.GetChatSettings(ctx, chatID)
	if err != nil {
		return nil, err
	}

	specs := make(map[string]FieldSpec)
	for _, spec := range ChatFieldSpecs() {
		specs[spec.Name] = spec
	}

	return func(field string) StoredValue {
		entry := effectiveChatField(specs[field], GlobalSettings{}, chat, found)
		if !entry.Overridden {
			return StoredValue{}
		}

		return StoredValue{Set: true, Value: entry.Effective}
	}, nil
}

// sameStoredValue compares the current value with the one a page was rendered
// from. A global field always has a value, so only its Value counts there.
func sameStoredValue(current, before StoredValue, global bool) bool {
	if global {
		return current.Value == before.Value
	}
	if current.Set != before.Set {
		return false
	}

	return !current.Set || current.Value == before.Value
}

// parseBatch validates every change against the scope's specs and returns the
// store form. Failures are collected per field into FieldErrors.
func parseBatch(changes []SettingChange, specs []FieldSpec, global bool, scope string) ([]StoredChange, error) {
	byName := make(map[string]FieldSpec, len(specs))
	for _, spec := range specs {
		byName[spec.Name] = spec
	}

	failures := make(FieldErrors)
	seen := make(map[string]bool, len(changes))
	stored := make([]StoredChange, 0, len(changes))
	for _, change := range changes {
		if seen[change.Field] {
			failures[change.Field] = fmt.Errorf("field %s appears more than once", change.Field)

			continue
		}
		seen[change.Field] = true

		spec, ok := byName[change.Field]
		if !ok {
			failures[change.Field] = fmt.Errorf("unknown %s settings field %q", scope, change.Field)

			continue
		}

		if change.Clear {
			if global && !spec.Clearable {
				failures[change.Field] = fmt.Errorf("field %s has no unset state and cannot be cleared", change.Field)

				continue
			}
			stored = append(stored, StoredChange{Field: change.Field, Clear: true})

			continue
		}

		value, err := spec.ParseAndValidate(change.Value)
		if err != nil {
			failures[change.Field] = err

			continue
		}
		stored = append(stored, StoredChange{Field: change.Field, Value: value})
	}

	if len(failures) > 0 {
		return nil, failures
	}

	return stored, nil
}

// GlobalFieldValue returns the raw stored value of one global settings field,
// as the UI compares and renders it.
func GlobalFieldValue(settings GlobalSettings, field string) string {
	switch field {
	case "character_name":
		return settings.CharacterName
	case "language":
		return settings.Language
	case "gender":
		return settings.Gender
	case "default_interactivity_mode":
		return string(settings.DefaultInteractivityMode)
	case "default_auto_summary_enabled":
		return strconv.FormatBool(settings.DefaultAutoSummaryEnabled)
	case "show_reply_previews":
		return strconv.FormatBool(settings.ShowReplyPreviews)
	case "default_preview_mode":
		return string(settings.DefaultPreviewMode)
	case "stale_message_age":
		return string(settings.StaleMessageAge)
	case "keep_tool_history":
		return strconv.FormatBool(settings.KeepToolHistory)
	case "web_search_enabled":
		return strconv.FormatBool(settings.WebSearchEnabled)
	case "url_fetch_policy":
		return string(settings.URLFetchPolicy)
	case "image_generation_enabled":
		return strconv.FormatBool(settings.ImageGenerationEnabled)
	case "chat_model":
		return settings.ChatModel
	case "summarize_model":
		return settings.SummarizeModel
	case "image_recognition_model":
		return settings.ImageRecognitionModel
	case "image_generation_model":
		return settings.ImageGenerationModel
	case "systemone_model":
		return settings.SystemOneModel
	case "default_interaction_profile":
		return string(settings.DefaultInteractionProfile)
	case "decision_instructions":
		return settings.DecisionInstructions
	case "image_recognition_enabled":
		return strconv.FormatBool(settings.ImageRecognitionEnabled)
	case "describe_images_before_deciding":
		return strconv.FormatBool(settings.DescribeImagesBeforeDeciding)
	case "scheduled_tasks_enabled":
		return strconv.FormatBool(settings.ScheduledTasksEnabled)
	default:
		value, _ := settings.RuntimeOrDefault().FieldValue(field)

		return value
	}
}

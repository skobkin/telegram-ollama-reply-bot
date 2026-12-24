package stickers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
)

// Errors of editing one sticker.
var (
	// ErrUnknownSticker: the set has no sticker with that identity.
	ErrUnknownSticker = errors.New("no such sticker in the set")
	// ErrStickerUnavailable: the sticker is no longer in Telegram, so its
	// annotations are only kept; forget in the YAML removes them.
	ErrStickerUnavailable = errors.New("the sticker is no longer in Telegram")
)

// SetView is one set with its stickers in stored order. It is a copy: changing
// it does not change the catalog.
type SetView struct {
	Summary  SetSummary
	SyncedAt time.Time
	Entries  []Entry
}

// SetView returns the set called name.
func (s *Service) SetView(name string) (SetView, bool) {
	state := s.current()
	set, ok := state.Set(name)
	if !ok {
		return SetView{}, false
	}
	entries := state.EntriesOf(name)
	for i := range entries {
		entries[i].Tags = slices.Clone(entries[i].Tags)
	}

	return SetView{Summary: summarize(set, entries), SyncedAt: set.SyncedAt, Entries: entries}, true
}

// EntryEdit is the whole editable content of one sticker.
type EntryEdit struct {
	SemanticID  string
	Description string
	Tags        []string
	Enabled     bool
}

// Version is a short fingerprint of the entry's editable fields and
// availability: the optimistic lock of one sticker. Other stickers of the set
// and Telegram-derived fields do not change it.
func (e Entry) Version() string {
	encoded, _ := json.Marshal([]any{e.SemanticID, e.Description, append([]string{}, e.Tags...), e.Enabled, e.Available})
	sum := sha256.Sum256(encoded)

	return hex.EncodeToString(sum[:8])
}

// UpdateEntry replaces the editable content of one sticker. Values are
// trimmed, and unlike an import a blank one clears the saved value. version is
// the Version of the entry the edit was made from; a different one is
// ErrConflict. An edit equal to the stored entry writes and records nothing.
// A *ValidationError names fields, semantic IDs and set names only.
func (s *Service) UpdateEntry(ctx context.Context, set, fileUniqueID string, edit EntryEdit, version string, actorID int64) (Entry, error) {
	if !s.opMu.TryLock() {
		return Entry{}, ErrBusy
	}
	defer s.opMu.Unlock()

	state := s.current()
	row, ok := state.Set(set)
	if !ok {
		return Entry{}, ErrUnknownSet
	}
	entries := state.EntriesOf(set)
	at := slices.IndexFunc(entries, func(e Entry) bool { return e.FileUniqueID == fileUniqueID })
	if at < 0 {
		return Entry{}, ErrUnknownSticker
	}
	old := entries[at]
	if !old.Available {
		return Entry{}, ErrStickerUnavailable
	}
	if old.Version() != version {
		return Entry{}, ErrConflict
	}

	updated := old
	updated.SemanticID = strings.TrimSpace(edit.SemanticID)
	updated.Description = strings.TrimSpace(edit.Description)
	updated.Tags = normalizeTags(edit.Tags)
	updated.Enabled = edit.Enabled
	if updated.SemanticID == old.SemanticID && updated.Description == old.Description &&
		sameTags(updated.Tags, old.Tags) && updated.Enabled == old.Enabled {
		old.Tags = slices.Clone(old.Tags)

		return old, nil
	}
	if err := validateEdit(state, updated); err != nil {
		return Entry{}, err
	}

	now := s.now()
	updated.UpdatedAt = now
	row.UpdatedAt, row.Revision = now, row.Revision+1
	entries[at] = updated
	next := replaceSet(state, row, entries)
	if err := ValidateState(next); err != nil {
		return Entry{}, err
	}
	idx := BuildIndex(next) // built before the commit; published after it

	plan := &ImportPlan{Set: row, ExpectedRevision: row.Revision - 1, SetEntries: []Entry{updated}, Next: next}
	if old.SemanticID != "" && old.SemanticID != updated.SemanticID {
		plan.Release = []string{old.FileUniqueID}
	}
	if err := s.store.ReplaceSet(ctx, plan); err != nil {
		return Entry{}, s.commitError("edit", set, err)
	}
	s.publish(next, idx)
	s.logger.Info("sticker edited", "set", set, "active", idx.Len())
	oldValue, newValue := changedValues(old, updated)
	s.recordEvent(ctx, actorID, audit.Event{
		Action: audit.ActionStickerEntryUpdate, Target: set + "/" + entryName(updated, old),
		OldValue: oldValue, NewValue: newValue,
	})

	updated.Tags = slices.Clone(updated.Tags)

	return updated, nil
}

// validateEdit applies the field rules to an edited entry. It is checked
// before ValidateState so that the refusal names no sticker identity.
func validateEdit(state State, e Entry) error {
	var issues issueList
	if e.SemanticID != "" {
		if err := ValidateSemanticID(e.SemanticID); err != nil {
			issues.addf("%v", err)
		}
		for _, other := range state.Entries {
			if other.SemanticID == e.SemanticID && (other.SetName != e.SetName || other.FileUniqueID != e.FileUniqueID) {
				issues.addf("semantic id %q is already used by a sticker in set %s", e.SemanticID, other.SetName)

				break
			}
		}
	}
	if err := ValidateDescription(e.Description); err != nil {
		issues.addf("%v", err)
	}
	if err := ValidateTags(e.Tags); err != nil {
		issues.addf("%v", err)
	}

	return issues.err(false)
}

// entryName is what the audit log calls a sticker: its new semantic ID, else
// the old one, else its position in the set.
func entryName(updated, old Entry) string {
	switch {
	case updated.SemanticID != "":
		return updated.SemanticID
	case old.SemanticID != "":
		return old.SemanticID
	default:
		return fmt.Sprintf("#%d", updated.Position)
	}
}

// changedValues are the old and new audit values of an edit. They list only
// what changed, so that the log's length cut cannot hide a change behind fields
// that stayed: a description changed alone always fits.
func changedValues(old, updated Entry) (string, string) {
	var before, after []string
	add := func(changed bool, value func(Entry) string) {
		if changed {
			before, after = append(before, value(old)), append(after, value(updated))
		}
	}
	add(old.SemanticID != updated.SemanticID, func(e Entry) string { return "id " + orNone(e.SemanticID) })
	add(old.Enabled != updated.Enabled, func(e Entry) string {
		if e.Enabled {
			return "on"
		}

		return "off"
	})
	add(old.Description != updated.Description, func(e Entry) string { return "description " + orNone(e.Description) })
	add(!sameTags(old.Tags, updated.Tags), func(e Entry) string { return "tags " + orNone(strings.Join(e.Tags, ", ")) })

	return strings.Join(before, "; "), strings.Join(after, "; ")
}

func orNone(value string) string {
	if value == "" {
		return "none"
	}

	return value
}

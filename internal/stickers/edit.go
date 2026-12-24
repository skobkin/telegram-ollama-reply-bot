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
	s.recordEvent(ctx, actorID, audit.Event{
		Action: audit.ActionStickerEntryUpdate, Target: set + "/" + entryName(updated, old),
		OldValue: entrySummary(old), NewValue: entrySummary(updated),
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

// entrySummary is the compact audit value of an entry's editable content.
func entrySummary(e Entry) string {
	id, enabled, tags := e.SemanticID, "off", strings.Join(e.Tags, ", ")
	if id == "" {
		id = "none"
	}
	if e.Enabled {
		enabled = "on"
	}
	if tags == "" {
		tags = "none"
	}
	out := fmt.Sprintf("id %s; %s; tags %s", id, enabled, tags)
	if e.Description != "" {
		out += "; " + e.Description
	}

	return out
}

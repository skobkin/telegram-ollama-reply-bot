package adminconfig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
)

// ErrSnapshotStale reports that the configuration changed after the snapshot
// was reviewed, so replacing it would discard changes nobody looked at.
// Nothing was written.
var ErrSnapshotStale = errors.New("configuration changed since the snapshot was reviewed")

// ExportSnapshot reads the whole current configuration: every global field,
// every chat override, every stored prompt, the access policy, the allowlist
// and every custom interaction profile. It reads under the settings write lock, so it never sees half of
// a write. The result is in canonical form: exporting an unchanged
// configuration twice gives the same bytes apart from ExportedAt. AppVersion
// is left for the caller to set.
func (s *Service) ExportSnapshot(ctx context.Context) (Snapshot, error) {
	var snap Snapshot
	err := s.locked(func() error {
		var err error
		snap, err = s.exportLocked(ctx)

		return err
	})
	if err != nil {
		return Snapshot{}, err
	}

	return snap, nil
}

// Fingerprint identifies the current configuration: the SHA-256 of the
// canonical snapshot, without the export time and version. A review stores it
// and ReplaceConfiguration refuses to apply when it no longer matches.
func (s *Service) Fingerprint(ctx context.Context) (string, error) {
	var fingerprint string
	err := s.locked(func() error {
		snap, err := s.exportLocked(ctx)
		if err != nil {
			return err
		}
		fingerprint, err = snapshotFingerprint(snap)

		return err
	})
	if err != nil {
		return "", err
	}

	return fingerprint, nil
}

// snapshotFingerprint hashes the configuration part of a snapshot.
func snapshotFingerprint(snap Snapshot) (string, error) {
	snap = normalizeSnapshot(snap)
	snap.AppVersion = ""
	snap.ExportedAt = time.Time{}

	encoded, err := EncodeSnapshot(snap)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)

	return hex.EncodeToString(sum[:]), nil
}

// exportLocked reads the configuration; the caller holds the write lock.
func (s *Service) exportLocked(ctx context.Context) (Snapshot, error) {
	global, err := s.store.GetGlobalSettings(ctx)
	if err != nil {
		return Snapshot{}, err
	}

	chatRows, err := s.store.ListChatSettings(ctx)
	if err != nil {
		return Snapshot{}, err
	}

	templates, err := s.store.ListPromptTemplates(ctx)
	if err != nil {
		return Snapshot{}, err
	}

	policy, err := s.AccessPolicy(ctx)
	if err != nil {
		return Snapshot{}, err
	}

	allowlist, err := s.store.ListWhitelistChats(ctx)
	if err != nil {
		return Snapshot{}, err
	}

	profiles, err := s.exportProfiles(ctx)
	if err != nil {
		return Snapshot{}, err
	}

	snap := Snapshot{
		Schema:         SnapshotSchema,
		CustomProfiles: profiles,
		ExportedAt:     s.now().UTC().Truncate(time.Second),
		Global:         exportGlobal(global),
		Access:         SnapshotAccess{Policy: policy, Allowlist: append([]int64{}, allowlist...)},
	}

	for _, row := range chatRows {
		if settings := exportChatSettings(row); len(settings) > 0 {
			snap.Chats = append(snap.Chats, SnapshotChat{ChatID: row.ChatID, Settings: settings})
		}
	}

	for _, template := range templates {
		if !IsPromptFeature(template.Feature) {
			continue
		}
		prompt := SnapshotPrompt{Scope: SnapshotScopeGlobal, Feature: template.Feature, Body: template.Template}
		if template.ScopeType == SnapshotScopeChat {
			prompt.Scope, prompt.ChatID = SnapshotScopeChat, template.ScopeID
		}
		snap.Prompts = append(snap.Prompts, prompt)
	}

	return normalizeSnapshot(snap), nil
}

// exportProfiles reads the custom profiles. A store without a profile catalog
// has none.
func (s *Service) exportProfiles(ctx context.Context) ([]SnapshotProfile, error) {
	store, ok := s.store.(ProfileStore)
	if !ok {
		return nil, nil
	}

	stored, err := store.ListCustomProfiles(ctx)
	if err != nil {
		return nil, err
	}

	profiles := make([]SnapshotProfile, 0, len(stored))
	for _, profile := range stored {
		profiles = append(profiles, snapshotProfileOf(profile))
	}

	return profiles, nil
}

// exportGlobal returns the canonical value of every global field. A stored
// empty value of a field that cannot be empty reads as its default, as the
// runtime resolves it; a value no spec accepts (a hand-edited database) is
// exported as stored, so the import review reports it.
func exportGlobal(global GlobalSettings) map[string]string {
	values := make(map[string]string)
	for _, spec := range GlobalFieldSpecs() {
		raw := GlobalFieldValue(global, spec.Name)
		if raw == "" && !spec.Clearable {
			raw = GlobalFieldDefault(spec)
		}
		values[spec.Name] = raw
	}

	return canonicalValues(values, globalSpecsByName())
}

// exportChatSettings returns the fields a chat overrides.
func exportChatSettings(chat ChatSettings) map[string]string {
	values := make(map[string]string)
	for _, spec := range ChatFieldSpecs() {
		if field := effectiveChatField(spec, GlobalSettings{}, chat, true); field.Overridden {
			values[spec.Name] = field.Effective
		}
	}

	return canonicalValues(values, chatSpecsByName())
}

// ReplaceConfiguration makes the stored configuration exactly the snapshot:
// global fields absent from it return to their defaults, chats and prompts
// not in it are removed, the access policy and allowlist are replaced, and so
// is the set of custom interaction profiles. The chat catalog and everything
// outside the configuration stay as they are.
//
// fingerprint is the value Fingerprint returned when the snapshot was
// reviewed. Under the write lock it is recomputed, and a mismatch returns
// ErrSnapshotStale without writing. An invalid snapshot returns a
// *SnapshotInvalidError without writing. The write is one transaction that
// writes the custom profiles first, so every profile the settings refer to
// exists when they are written. The custom profile catalog then reloads (under
// the write lock, as after a profile edit, and before any hook below runs), so
// the decision engine sees the restored profiles. The global change hook then
// fires once for each global field whose value changed. Rows written get
// actorID as their updater and the current time.
func (s *Service) ReplaceConfiguration(ctx context.Context, snap Snapshot, fingerprint string, actorID int64) error {
	if err := s.ValidateSnapshot(snap); err != nil {
		return err
	}
	snap = normalizeSnapshot(snap)
	incoming := resolvedGlobal(snap)

	var changed []StoredChange
	err := s.locked(func() error {
		current, err := s.exportLocked(ctx)
		if err != nil {
			return err
		}
		currentFingerprint, err := snapshotFingerprint(current)
		if err != nil {
			return err
		}
		if currentFingerprint != fingerprint {
			return ErrSnapshotStale
		}

		if err := s.store.ReplaceConfiguration(ctx, replacementOf(snap, incoming), actorID); err != nil {
			return fmt.Errorf("replace configuration: %w", err)
		}

		// Committed: the rest runs even when the request was canceled.
		postCtx, cancel := postCommitContext(ctx)
		defer cancel()

		before := resolvedGlobal(current)
		for _, spec := range GlobalFieldSpecs() {
			if before[spec.Name] != incoming[spec.Name] {
				changed = append(changed, StoredChange{Field: spec.Name, Value: incoming[spec.Name]})
			}
		}
		s.recordAudit(postCtx, actorID, audit.Event{
			Action: audit.ActionBackupImport,
			Scope:  audit.ScopeGlobal,
			Target: "configuration",
			Detail: importDetail(len(changed), snap),
		})
		s.notifyProfilesChanged(postCtx)

		return nil
	})
	if err != nil {
		return err
	}

	for _, change := range changed {
		s.notifyGlobalChanged(ctx, change.Field, change.Value, actorID)
	}

	return nil
}

// importDetail is the audit detail of a configuration import: how many global
// fields it changed, then what the snapshot holds in total (chats with
// overrides, prompts, allowlist entries, custom profiles; not how many of those
// changed), never its content.
func importDetail(globalChanged int, snap Snapshot) string {
	chats := 0
	for _, chat := range snap.Chats {
		if len(chat.Settings) > 0 {
			chats++
		}
	}

	return fmt.Sprintf("global fields changed: %d; snapshot holds %d chats with overrides, %d prompts, %d allowlist entries, %d custom profiles",
		globalChanged, chats, len(snap.Prompts), len(snap.Access.Allowlist), len(snap.CustomProfiles))
}

// replacementOf converts a validated, normalized snapshot to the store form.
func replacementOf(snap Snapshot, global map[string]string) ConfigurationReplacement {
	replacement := ConfigurationReplacement{
		Global:       global,
		AccessPolicy: snap.Access.Policy,
		Allowlist:    append([]int64{}, snap.Access.Allowlist...),
	}

	for _, profile := range snap.CustomProfiles {
		replacement.Profiles = append(replacement.Profiles, profile.customProfile())
	}

	for _, chat := range snap.Chats {
		if len(chat.Settings) > 0 {
			replacement.Chats = append(replacement.Chats, ChatOverrides(chat))
		}
	}

	for _, prompt := range snap.Prompts {
		replacement.Prompts = append(replacement.Prompts, PromptTemplate{
			Feature:   prompt.Feature,
			ScopeType: prompt.Scope,
			ScopeID:   prompt.ChatID,
			Template:  prompt.Body,
		})
	}

	return replacement
}

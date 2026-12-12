package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

var _ adminconfig.ProfileStore = (*Store)(nil)

// The custom interaction profile catalog (#163, table interaction_profiles) is
// durable operator-managed configuration. Writes go through
// adminconfig.Service, which serializes them with the settings writes that
// reference a profile.

const profileColumns = `id, name, allow_react, allow_reply, reaction_threshold, reply_threshold,
relevance_weight, contribution_weight, intrusion_penalty, reaction_suitability_min,
reply_suitability_min, max_intrusion, revision, created_at, updated_at, updated_by`

type profileScanner interface {
	Scan(dest ...any) error
}

func scanProfile(row profileScanner) (adminconfig.CustomProfile, error) {
	var (
		profile              adminconfig.CustomProfile
		id                   string
		createdAt, updatedAt string
	)
	if err := row.Scan(&id, &profile.Name, &profile.AllowReact, &profile.AllowReply,
		&profile.ReactionThreshold, &profile.ReplyThreshold, &profile.RelevanceWeight, &profile.ContributionWeight,
		&profile.IntrusionPenalty, &profile.ReactionSuitabilityMin, &profile.ReplySuitabilityMin, &profile.MaxIntrusion,
		&profile.Revision, &createdAt, &updatedAt, &profile.UpdatedBy); err != nil {
		return adminconfig.CustomProfile{}, err
	}
	profile.ID = adminconfig.InteractionProfile(id)
	profile.CreatedAt, profile.UpdatedAt = parseSQLiteTime(createdAt), parseSQLiteTime(updatedAt)

	return profile, nil
}

// ListCustomProfiles returns every custom profile ordered by name, ignoring
// case.
func (s *Store) ListCustomProfiles(ctx context.Context) ([]adminconfig.CustomProfile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+profileColumns+` FROM interaction_profiles ORDER BY name COLLATE NOCASE ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list custom profiles: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var result []adminconfig.CustomProfile
	for rows.Next() {
		profile, err := scanProfile(rows)
		if err != nil {
			return nil, fmt.Errorf("scan custom profile: %w", err)
		}
		result = append(result, profile)
	}

	return result, rows.Err()
}

// GetCustomProfile returns one custom profile; found is false for an unknown
// ID.
func (s *Store) GetCustomProfile(ctx context.Context, id adminconfig.InteractionProfile) (adminconfig.CustomProfile, bool, error) {
	profile, err := scanProfile(s.db.QueryRowContext(ctx, `SELECT `+profileColumns+` FROM interaction_profiles WHERE id = ?`, string(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return adminconfig.CustomProfile{}, false, nil
	}
	if err != nil {
		return adminconfig.CustomProfile{}, false, fmt.Errorf("get custom profile: %w", err)
	}

	return profile, true, nil
}

// InsertCustomProfile stores a new profile at revision 1. A name another
// profile already has (ignoring case) is adminconfig.ErrProfileNameTaken.
func (s *Store) InsertCustomProfile(ctx context.Context, profile adminconfig.CustomProfile) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO interaction_profiles(id, name, allow_react, allow_reply, reaction_threshold, reply_threshold,
  relevance_weight, contribution_weight, intrusion_penalty, reaction_suitability_min, reply_suitability_min,
  max_intrusion, revision, created_at, updated_at, updated_by)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`,
		string(profile.ID), profile.Name, profile.AllowReact, profile.AllowReply,
		profile.ReactionThreshold, profile.ReplyThreshold, profile.RelevanceWeight, profile.ContributionWeight,
		profile.IntrusionPenalty, profile.ReactionSuitabilityMin, profile.ReplySuitabilityMin, profile.MaxIntrusion,
		formatSQLiteTime(profile.CreatedAt), formatSQLiteTime(profile.UpdatedAt), profile.UpdatedBy)
	if err != nil {
		return profileWriteError("insert custom profile", err)
	}

	return nil
}

// UpdateCustomProfile replaces the editable content of a profile and
// increments its revision when the stored revision equals expectedRevision.
func (s *Store) UpdateCustomProfile(ctx context.Context, profile adminconfig.CustomProfile, expectedRevision int64) error {
	result, err := s.db.ExecContext(ctx, `
UPDATE interaction_profiles SET name = ?, allow_react = ?, allow_reply = ?, reaction_threshold = ?,
  reply_threshold = ?, relevance_weight = ?, contribution_weight = ?, intrusion_penalty = ?,
  reaction_suitability_min = ?, reply_suitability_min = ?, max_intrusion = ?,
  revision = revision + 1, updated_at = ?, updated_by = ?
WHERE id = ? AND revision = ?`,
		profile.Name, profile.AllowReact, profile.AllowReply, profile.ReactionThreshold,
		profile.ReplyThreshold, profile.RelevanceWeight, profile.ContributionWeight, profile.IntrusionPenalty,
		profile.ReactionSuitabilityMin, profile.ReplySuitabilityMin, profile.MaxIntrusion,
		formatSQLiteTime(profile.UpdatedAt), profile.UpdatedBy, string(profile.ID), expectedRevision)
	if err != nil {
		return profileWriteError("update custom profile", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("update custom profile: %w", err)
	}
	if affected > 0 {
		return nil
	}

	// No row matched: the profile is gone or its revision moved on.
	_, found, err := s.GetCustomProfile(ctx, profile.ID)
	if err != nil {
		return err
	}
	if !found {
		return adminconfig.ErrProfileNotFound
	}

	return adminconfig.ErrProfileStale
}

// DeleteCustomProfile removes a profile. References are the caller's concern.
func (s *Store) DeleteCustomProfile(ctx context.Context, id adminconfig.InteractionProfile) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM interaction_profiles WHERE id = ?`, string(id))
	if err != nil {
		return fmt.Errorf("delete custom profile: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete custom profile: %w", err)
	}
	if affected == 0 {
		return adminconfig.ErrProfileNotFound
	}

	return nil
}

// ProfileReferences reports whether the global default profile and which chat
// overrides are the profile, chats in ascending ID order.
func (s *Store) ProfileReferences(ctx context.Context, id adminconfig.InteractionProfile) (bool, []int64, error) {
	var global bool
	if err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM global_settings WHERE id = 1 AND default_interaction_profile = ?)`, string(id)).Scan(&global); err != nil {
		return false, nil, fmt.Errorf("read global profile reference: %w", err)
	}

	rows, err := s.db.QueryContext(ctx, `SELECT chat_id FROM chat_settings WHERE interaction_profile = ? ORDER BY chat_id ASC`, string(id))
	if err != nil {
		return false, nil, fmt.Errorf("read chat profile references: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var chatIDs []int64
	for rows.Next() {
		var chatID int64
		if err := rows.Scan(&chatID); err != nil {
			return false, nil, fmt.Errorf("scan chat profile reference: %w", err)
		}
		chatIDs = append(chatIDs, chatID)
	}
	if err := rows.Err(); err != nil {
		return false, nil, fmt.Errorf("read chat profile references: %w", err)
	}

	return global, chatIDs, nil
}

// profileWriteError maps the name uniqueness violation to the typed error.
// The driver reports it as "UNIQUE constraint failed: interaction_profiles.name".
func profileWriteError(operation string, err error) error {
	if strings.Contains(err.Error(), "UNIQUE constraint failed: interaction_profiles.name") {
		return adminconfig.ErrProfileNameTaken
	}

	return fmt.Errorf("%s: %w", operation, err)
}

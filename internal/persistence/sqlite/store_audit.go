package sqlite

import (
	"context"
	"fmt"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
)

var _ audit.Store = (*Store)(nil)

// InsertAuditEvent stores one audit record and returns it with its ID. The
// time is kept in UTC at second precision, a fixed-width form that sorts as
// text, so retention comparisons are plain string comparisons.
func (s *Store) InsertAuditEvent(ctx context.Context, event audit.Event) (audit.Event, error) {
	result, err := s.db.ExecContext(ctx, `
INSERT INTO admin_audit_log(at, actor_id, source, action, scope, chat_id, target, old_value, new_value, detail)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		formatSQLiteTime(event.At), event.ActorID, string(event.Source), event.Action, string(event.Scope),
		event.ChatID, event.Target, event.OldValue, event.NewValue, event.Detail,
	)
	if err != nil {
		return audit.Event{}, fmt.Errorf("insert audit event: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return audit.Event{}, fmt.Errorf("read audit event id: %w", err)
	}
	event.ID = id

	return event, nil
}

// ListAuditEvents returns the matching records, highest ID first (the order
// they were committed in, newest first). Before is a keyset cursor, so paging
// stays stable while new records arrive. A non-positive Limit is unbounded; the
// service applies the page size.
func (s *Store) ListAuditEvents(ctx context.Context, filter audit.Filter) ([]audit.Event, error) {
	var (
		conditions []string
		args       []any
	)
	if filter.ActorID != 0 {
		conditions = append(conditions, "actor_id = ?")
		args = append(args, filter.ActorID)
	}
	if filter.ChatID != 0 {
		conditions = append(conditions, "chat_id = ?")
		args = append(args, filter.ChatID)
	}
	switch filter.Scope {
	case audit.ScopeGlobal:
		// Global records have chat_id 0; this form uses the (chat_id, id) index.
		conditions = append(conditions, "chat_id = 0")
	case audit.ScopeChat:
		conditions = append(conditions, "chat_id != 0")
	}
	if filter.Action != "" {
		conditions = append(conditions, "action = ?")
		args = append(args, filter.Action)
	}
	if filter.Before > 0 {
		conditions = append(conditions, "id < ?")
		args = append(args, filter.Before)
	}

	// The WHERE clause is built from the fixed conditions above; every value
	// is a bound parameter.
	query := `SELECT id, at, actor_id, source, action, scope, chat_id, target, old_value, new_value, detail FROM admin_audit_log`
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ") //nolint:gosec // fixed conditions, bound values
	}
	query += " ORDER BY id DESC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	rows, err := s.db.QueryContext(ctx, query, args...) //nolint:gosec // fixed conditions, bound values
	if err != nil {
		return nil, fmt.Errorf("list audit events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var events []audit.Event
	for rows.Next() {
		var (
			event         audit.Event
			at            string
			source, scope string
		)
		if err := rows.Scan(&event.ID, &at, &event.ActorID, &source, &event.Action, &scope,
			&event.ChatID, &event.Target, &event.OldValue, &event.NewValue, &event.Detail); err != nil {
			return nil, fmt.Errorf("scan audit event: %w", err)
		}
		event.At = parseSQLiteTime(at)
		event.Source = audit.Source(source)
		event.Scope = audit.Scope(scope)
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list audit events: %w", err)
	}

	return events, nil
}

// PruneAuditEvents deletes the records recorded strictly before the cutoff
// and returns how many it removed.
func (s *Store) PruneAuditEvents(ctx context.Context, before time.Time) (int64, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM admin_audit_log WHERE at < ?`, formatSQLiteTime(before))
	if err != nil {
		return 0, fmt.Errorf("prune audit events: %w", err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count pruned audit events: %w", err)
	}

	return removed, nil
}

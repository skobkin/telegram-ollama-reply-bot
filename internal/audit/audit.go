// Package audit keeps the administrative audit log (#117): a record of who
// changed which administrative setting, access rule or dataset, when, and from
// which interface.
//
// # Persistence decision
//
// The audit log is durable operator data, not conversational state. Unlike
// chat history, summaries and caches, which stay volatile (see AGENTS.md,
// "Privacy And State"), audit records are written to SQLite (table
// admin_audit_log) and survive restarts; that is their purpose. Only
// administrators act, so the log holds administrator actions and nothing about
// ordinary chat participants beyond the chat ID an override applies to.
//
// What is stored: the time, the acting administrator's Telegram user ID, the
// interface (web or telegram), an action code, the scope (global or one chat),
// the target (setting name, feature, dataset or item ID) and the old and new
// values. Values are the canonical setting value cut to 256 characters
// (Truncate). Prompt templates and other multiline fields are never stored as
// text: callers pass Summarize(text), a fingerprint with the size, so a
// prompt body cannot reach the log. Secrets are not runtime settings and never
// pass through the audit log.
//
// What is not stored: chat history, message text, prompt bodies, credentials,
// and anything the caller did not hand to Record. The administrator's ID is
// kept in the table so the viewer can show a display name; it is never logged
// and never rendered (docs/specs/admin_audit_log.md).
//
// Retention: the audit_retention_days runtime setting (default 180, 0 keeps
// everything). Service.Prune deletes older records; the application runs it at
// start and once a day.
//
// Recording is best-effort and lives in the application layer: services call
// Recorder.Record after a change succeeded, so every interface produces the
// same records, and a failed audit write never undoes the change.
package audit

import (
	"context"
	"time"
)

// Source names the interface an administrator acted through.
type Source string

const (
	// SourceWeb marks changes made in the web admin UI.
	SourceWeb Source = "web"
	// SourceTelegram marks changes made in the Telegram admin menu.
	SourceTelegram Source = "telegram"
	// SourceUnknown marks a change whose entry point did not set a source.
	// Record uses it instead of dropping the record: an audit log fails
	// towards recording.
	SourceUnknown Source = "unknown"
)

// Valid reports whether the source is a known interface or SourceUnknown.
func (s Source) Valid() bool { return s == SourceWeb || s == SourceTelegram || s == SourceUnknown }

// Scope says whether an action applies to the whole bot or to one chat.
type Scope string

const (
	// ScopeGlobal is a bot-wide action; its ChatID is 0.
	ScopeGlobal Scope = "global"
	// ScopeChat is an action on one chat; its ChatID is that chat.
	ScopeChat Scope = "chat"
)

// Action codes. The set is open: later stages add further codes.
const (
	ActionSettingSet          = "setting.set"
	ActionSettingClear        = "setting.clear"
	ActionChatOverrideSet     = "chat.override.set"
	ActionChatOverrideClear   = "chat.override.clear"
	ActionChatResetSettings   = "chat.reset.settings"
	ActionChatResetAll        = "chat.reset.all"
	ActionPromptSet           = "prompt.set"
	ActionPromptReset         = "prompt.reset"
	ActionAccessPolicy        = "access.policy"
	ActionAccessAllowlistAdd  = "access.allowlist.add"
	ActionAccessAllowlistDrop = "access.allowlist.remove"
	ActionBackupImport        = "backup.import"
	ActionBackupExport        = "backup.export"
	ActionStatsReset          = "stats.reset"
	ActionSchedulePause       = "schedule.pause"
	ActionScheduleResume      = "schedule.resume"
	ActionScheduleRemove      = "schedule.remove"
	ActionScheduleRun         = "schedule.run"
	ActionProfileCreate       = "profile.create"
	ActionProfileUpdate       = "profile.update"
	ActionProfileDelete       = "profile.delete"
	ActionStickerImport       = "sticker.import"
	ActionStickerSetEnable    = "sticker.set.enable"
	ActionStickerSetDisable   = "sticker.set.disable"
	ActionStickerSetRemove    = "sticker.set.remove"
	ActionStickerEntryUpdate  = "sticker.entry.update"
)

// Event is one audit record.
type Event struct {
	// ID is assigned by the store; it orders records and is the paging key.
	ID int64
	// At is when the change was recorded, in UTC. Record fills it in when zero.
	At time.Time
	// ActorID is the administrator's Telegram user ID.
	ActorID int64
	// Source is the interface used. Record takes it from the context (see
	// WithSource) when empty, and uses SourceUnknown when the context has none.
	Source Source
	// Action is the action code, e.g. ActionSettingSet.
	Action string
	// Scope is ScopeGlobal or ScopeChat.
	Scope Scope
	// ChatID is the affected chat; 0 for ScopeGlobal.
	ChatID int64
	// Target names what changed: a field, feature, dataset or item ID.
	Target string
	// OldValue and NewValue are the shortened canonical values, or Summarize
	// fingerprints for prompts and multiline fields.
	OldValue string
	NewValue string
	// Detail carries counts and similar context; never text of chats or prompts.
	Detail string
}

// Recorder is what services call to record an administrative action.
type Recorder interface {
	Record(ctx context.Context, event Event) error
}

// Filter narrows List. Zero fields do not filter.
type Filter struct {
	// ActorID keeps records of one administrator.
	ActorID int64
	// ChatID keeps records scoped to one chat. Chat IDs are never 0, so 0
	// means no filter, not "global".
	ChatID int64
	// Scope keeps global-only (ScopeGlobal) or chat-only (ScopeChat) records;
	// empty keeps both. ScopeGlobal is how "global only" is listed, since
	// ChatID 0 means no filter.
	Scope Scope
	// Action keeps records with exactly this action code.
	Action string
	// Before is the keyset cursor: only records with ID < Before are returned.
	// Pass the ID of the last record of the previous page.
	Before int64
	// Limit is the page size; 0 selects DefaultLimit and values above
	// MaxLimit are cut to it.
	Limit int
}

// Page sizes of List.
const (
	DefaultLimit = 50
	MaxLimit     = 200
)

// Store persists audit records. It is implemented by the SQLite store.
type Store interface {
	// InsertAuditEvent stores the event and returns it with its ID set.
	InsertAuditEvent(ctx context.Context, event Event) (Event, error)
	// ListAuditEvents returns the matching records, newest (highest ID) first.
	ListAuditEvents(ctx context.Context, filter Filter) ([]Event, error)
	// PruneAuditEvents deletes records recorded strictly before the cutoff and
	// returns how many were removed.
	PruneAuditEvents(ctx context.Context, before time.Time) (int64, error)
}

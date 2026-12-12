package state

import (
	"context"
	"time"
)

type ConversationScope struct {
	ChatID  int64
	TopicID int
}

type ImageMeta struct {
	FileID       string
	FileUniqueID string
	Width        int
	Height       int
	FileSize     int
}

func (i *ImageMeta) CacheKey() string {
	if i == nil {
		return ""
	}
	if i.FileUniqueID != "" {
		return i.FileUniqueID
	}

	return i.FileID
}

type Message struct {
	Name          string
	Username      string
	Text          string
	IsMe          bool
	IsUserRequest bool
	ReplyTo       *Message
	HasImage      bool
	Image         string
	ImageMeta     *ImageMeta
	// Attachment describes non-photo, non-text content (sticker, poll, dice,
	// chart, voice, ...) as text. nil for ordinary messages.
	Attachment *Attachment
	ChatID     int64
	TopicID    int
	MessageID  int
	FromID     int64
	// SharedSender marks a message sent anonymously or on behalf of a chat:
	// FromID is then a placeholder shared by unrelated senders and identifies
	// nobody.
	SharedSender bool
	CreatedAt    time.Time
	Reactions    []Reaction
}

// Reaction is one actor's reaction stored on a history message. Reactions
// come from two directions: users reacting to the bot's own messages (the
// only direction Telegram reports to bots, stored via SetMessageReactions,
// which replaces a user's set wholesale on every update), and the bot
// itself reacting to a user's message on behalf of a model-authored tool
// call (stored via SetBotReaction, which replaces only the bot's single
// entry — Telegram allows one bot reaction per message). Rendering treats
// both identically: `Emoji` plus the actor attribution.
type Reaction struct {
	UserID    int64
	Name      string
	Username  string
	Emoji     string
	UpdatedAt time.Time
}

type ConversationSnapshot struct {
	Messages            []Message
	EarlierSummary      string
	SummaryMessageCount int
	MessageCount        int
	ApproxBytes         int64
	LastUpdatedAtUTC    time.Time
	// Revision is the version of the raw history this snapshot was taken at.
	// Raw-history mutations that can make derived state stale (reaction
	// changes, head trims) bump it, so a summary generated from this
	// snapshot can be committed only against an unchanged revision.
	Revision int64
}

// ConversationStore is the conversation history storage contract (see
// docs/specs/history_storage_contract.md). Every operation takes a context
// and returns an error: a canceled or expired context is returned as is
// before anything is changed, and a remote backend reports ErrUnavailable and
// the other storage errors. Normal absence and idempotent no-ops are in-band
// results, not errors.
type ConversationStore interface {
	// AppendMessage adds one message to the scope's history.
	AppendMessage(ctx context.Context, scope ConversationScope, msg Message) (AppendResult, error)
	// Snapshot returns a copy of the scope's raw history and summary state; a
	// scope without a conversation yields an empty snapshot with Revision 0.
	Snapshot(ctx context.Context, scope ConversationScope) (ConversationSnapshot, error)
	Search(ctx context.Context, scope ConversationScope, query HistorySearchQuery) ([]HistorySearchMatch, error)
	// SetEarlierSummary stores a summary covering the first
	// summaryMessageCount raw messages. historyRevision must be the
	// Revision of the snapshot the summary was rendered from: if the raw
	// history changed in the meantime (reaction change, head trim) or the
	// stream no longer exists (reset, eviction), the commit is rejected and
	// returns ErrStale instead of restoring stale derived state.
	SetEarlierSummary(ctx context.Context, scope ConversationScope, text string, summaryMessageCount int, historyRevision int64) error
	// SetMessageReactions atomically replaces all reactions of a single user
	// on one of the bot's own messages (IsMe) identified by its Telegram
	// message ID within the chat. It handles incoming Telegram reaction
	// updates only; bot-authored reactions use SetBotReaction. Reaction
	// updates carry no topic, so all topic streams of the chat are searched;
	// Telegram message IDs are unique per chat. updateSeq is the sequential
	// Telegram update ID of the reaction update: concurrent handlers do not
	// preserve arrival order, so a call whose updateSeq is not newer than the
	// last applied one for this user and message is rejected as stale,
	// including after removals (ReactionStale). An empty reactions slice removes
	// that user's reactions. Reports ReactionTargetMissing when the target
	// message is not in history (restart, trim, reset, or a reaction on a
	// non-bot message).
	SetMessageReactions(ctx context.Context, chatID int64, messageID int, userID int64, updateSeq int64, reactions []Reaction) (ReactionResult, error)
	// SetBotReaction records the bot's own reaction on an existing user
	// message (!IsMe) in the given conversation scope, identified by its
	// Telegram message ID. It replaces only the bot's previous entry for
	// that message (Telegram allows one bot reaction per message) and
	// preserves every other user's reactions. Recording the identical
	// reaction again reports ReactionUnchanged without touching accounting or
	// revisions.
	// Outgoing actions have no Telegram update sequence — bots never observe
	// their own reactions — so ordering is the sender's responsibility
	// (per-target serialization) and no staleness sequencing applies here.
	// Unlike SetMessageReactions the lookup is scope-direct: the sender
	// knows the exact conversation scope of the triggering message. Reports
	// ReactionTargetMissing when the stream or target message is missing
	// (restart, trim, reset) or the target is a bot message; a confirmed
	// Telegram send still counts as a successful tool action in that case.
	SetBotReaction(ctx context.Context, scope ConversationScope, messageID int, reaction Reaction) (ReactionResult, error)
	// RememberSearchURLs records URLs returned by a web search or by a feed
	// tool (feed URLs from find_feeds, item links from read_feed) in this
	// conversation, so the URL fetch policy can still trust them in a later
	// run. The set keeps the newest unique entries up to a fixed bound, is
	// never persisted, and is dropped with the conversation (reset,
	// eviction). Nothing is stored for a scope without a conversation.
	RememberSearchURLs(ctx context.Context, scope ConversationScope, urls []string) error
	// SearchURLs returns the remembered tool-returned URLs, oldest first.
	SearchURLs(ctx context.Context, scope ConversationScope) ([]string, error)
	Reset(ctx context.Context, scope ConversationScope) error
	ResetChat(ctx context.Context, chatID int64) error
}

type ImageStore interface {
	Get(imageMeta *ImageMeta) (string, bool)
	Set(imageMeta *ImageMeta, description string)
}

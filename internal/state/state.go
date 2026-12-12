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
	// Seq is the message's sequence number within its stream, assigned by
	// the store on append (input values are ignored). It starts at 1 and
	// increases by one per stored message; a stream recreated after a reset
	// or eviction starts over at 1. Summary coverage is tracked by it, never
	// by slice position.
	Seq int64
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
	Messages []Message
	// EarlierSummary is the committed summary; a summary exists iff it is
	// non-empty.
	EarlierSummary string
	// SummarizedThrough is the Seq of the last message the summary covers,
	// 0 without a summary. The context view starts at the first retained
	// message with a greater Seq.
	SummarizedThrough int64
	// Gap reports that messages after the summary's coverage were lost to
	// a head trim before any summary covered them: the summary plus the
	// retained messages are not the whole conversation. It is false
	// without a summary.
	Gap              bool
	MessageCount     int
	ApproxBytes      int64
	LastUpdatedAtUTC time.Time
	// Revision is the version of the raw history this snapshot was taken at.
	// Raw-history mutations that can make derived state stale (reaction
	// changes, summary commits) bump it, so a summary generated from this
	// snapshot can be committed only against an unchanged revision. Appends
	// and head trims do not change it: coverage is tracked by Seq.
	Revision int64
}

// UnsummarizedStart returns the index in Messages of the first retained
// message the summary does not cover: the first with Seq greater than
// SummarizedThrough, or len(Messages) when the summary covers them all. It is
// 0 without a summary. Coverage is a sequence number, never a count, so head
// trims cannot shift the boundary.
func (s ConversationSnapshot) UnsummarizedStart() int {
	if s.EarlierSummary == "" {
		return 0
	}
	for i, msg := range s.Messages {
		if msg.Seq > s.SummarizedThrough {
			return i
		}
	}

	return len(s.Messages)
}

// SummaryCommit is a summary of the messages FromSeq..ThroughSeq (inclusive)
// folded together with the summary that existed when Revision was read.
type SummaryCommit struct {
	Text       string
	FromSeq    int64 // first message folded in
	ThroughSeq int64 // last message folded in
	Revision   int64
}

// ConversationStore is the conversation history storage contract (see
// docs/specs/history_storage_contract.md). It has no full-history read: every
// read is bounded or content-free, and the full snapshot exists only on the
// memory backend's Go type, for tests and debugging. Every operation takes a context
// and returns an error: a canceled or expired context is returned as is
// before anything is changed, and a remote backend reports ErrUnavailable and
// the other storage errors. Normal absence and idempotent no-ops are in-band
// results, not errors.
type ConversationStore interface {
	// AppendMessage adds one message to the scope's history.
	AppendMessage(ctx context.Context, scope ConversationScope, msg Message) (AppendResult, error)
	// Overview returns the scope's retention and summary state without any
	// message text; a scope without a conversation yields the zero Overview.
	Overview(ctx context.Context, scope ConversationScope) (Overview, error)
	// ReadTail returns the context view selected by q (see
	// ConversationSnapshot.TailStart) together with its overview, read
	// coherently. It is not capped by MaxReadMessages: the limits are
	// operator settings, and zero limits return the whole context view.
	ReadTail(ctx context.Context, scope ConversationScope, q TailQuery) (Tail, error)
	// ReadRange returns the retained messages with Seq greater than afterSeq,
	// oldest first, at most limit of them and never more than
	// MaxReadMessages (a limit below 1 asks for that cap), together with the
	// overview they were read with.
	ReadRange(ctx context.Context, scope ConversationScope, afterSeq int64, limit int) (Range, error)
	// GetMessages returns the retained messages with the given Telegram
	// message IDs, in the order asked; missing IDs and IDs below 1 are
	// skipped. Only the first MaxReadMessages IDs are looked up.
	GetMessages(ctx context.Context, scope ConversationScope, ids []int) ([]Message, error)
	// GetMessageWindow returns the retained message with the given Telegram
	// message ID and up to before and after neighbours on each side (see
	// Window), with the overview it was read with.
	GetMessageWindow(ctx context.Context, scope ConversationScope, messageID, before, after int) (Window, error)
	// ListReplies returns the retained direct replies to parentID, oldest
	// first, skipping the messages whose IDs are in excludeIDs, at most limit
	// of them and never more than MaxReadMessages (a limit below 1 asks for
	// that cap). Only the first MaxReadMessages excluded IDs are honoured; the
	// rest are ignored. more reports that further replies remain beyond the
	// limit.
	ListReplies(ctx context.Context, scope ConversationScope, parentID int, excludeIDs []int, limit int) (replies []Message, more bool, err error)
	// ScanBackward returns the retained messages matching f with Seq below
	// beforeSeq (0 starts at the newest), newest first, at most limit of them
	// and never more than MaxReadMessages (a limit below 1 asks for that
	// cap). See ScanPage for paging.
	ScanBackward(ctx context.Context, scope ConversationScope, f ScanFilter, beforeSeq int64, limit int) (ScanPage, error)
	// Search runs a lexical and fuzzy search over the retained messages and
	// reports how many it searched. It returns at most query.Limit matches and
	// never more than MaxReadMessages (a limit below 1 asks for that cap).
	Search(ctx context.Context, scope ConversationScope, query HistorySearchQuery) (SearchResult, error)
	// SetEarlierSummary stores a summary covering the messages through
	// commit.ThroughSeq. commit.Revision must be the Revision of the snapshot
	// the summary was rendered from. It returns ErrStale when the revision
	// differs (reaction change, another commit), the stream no longer exists
	// (reset, eviction), or ThroughSeq does not advance SummarizedThrough;
	// and ErrInvalid when the text is empty, FromSeq is below 1 or above
	// ThroughSeq, or ThroughSeq exceeds the last assigned Seq. Head trims
	// during generation do not reject a commit. A commit whose FromSeq skips
	// messages after an existing summary's coverage records a gap.
	SetEarlierSummary(ctx context.Context, scope ConversationScope, commit SummaryCommit) error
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
	// Stats returns content-free aggregates of the store: no scope, key or
	// text appears in them.
	Stats(ctx context.Context) (ConversationStats, error)
}

// ConversationStats are content-free aggregates of a conversation store.
// Streams, Messages and ApproxBytes describe what is retained now; the other
// fields are monotonic counters since the process of the store started.
type ConversationStats struct {
	Streams     int
	Messages    int
	ApproxBytes int64
	// StreamEvictions counts streams dropped to honour a limit; a Reset is not
	// an eviction.
	StreamEvictions int64
	// TrimmedMessages counts messages dropped from a stream's head to honour
	// the byte limit.
	TrimmedMessages int64
	// SummaryCommits counts accepted summary commits.
	SummaryCommits int64
	// SummaryRejections counts summary commits rejected as stale.
	SummaryRejections int64
}

// ImageStore is the cache of image descriptions, keyed by ImageMeta.CacheKey.
// It is a cache: every operation takes a context and may fail, and a failure
// must be treated as a miss (or a dropped write), never as a failed turn. A done
// context is returned as is before anything is read or changed. A meta that is
// nil or has an empty cache key is ignored: it is never found and never stored.
type ImageStore interface {
	// Get returns the cached description of one image.
	Get(ctx context.Context, meta *ImageMeta) (string, bool, error)
	// GetMany returns the cached descriptions of the images, keyed by cache
	// key. Only hits are present; the result is empty (never nil) when nothing
	// is cached.
	GetMany(ctx context.Context, metas []*ImageMeta) (map[string]string, error)
	// Set stores the description of one image, replacing an older one.
	Set(ctx context.Context, meta *ImageMeta, description string) error
	// Stats returns content-free aggregates of the cache.
	Stats(ctx context.Context) (ImageStats, error)
}

// ImageStats are content-free aggregates of an image store. Entries and
// ApproxBytes describe what is cached now; the other fields are monotonic
// counters since the process of the store started. Hits and Misses count
// lookups per image, by Get and GetMany alike.
type ImageStats struct {
	Entries     int
	ApproxBytes int64
	Hits        int64
	Misses      int64
	// Evictions counts entries dropped to honour the byte limit; entries that
	// outlive their TTL are expired, not evicted.
	Evictions int64
}

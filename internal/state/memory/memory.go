package memory

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"sync"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

const (
	defaultMaxBytes           int64         = 256 << 20 // 256 MiB
	defaultHistoryMaxBytes    int64         = 160 << 20 // 160 MiB
	defaultHistoryStreamsMax                = 1024
	defaultImageCacheMaxBytes int64         = 64 << 20 // 64 MiB
	defaultImageCacheTTL      time.Duration = 24 * time.Hour

	// reactionSeqRecordApproxBytes approximates one reactionSeq map entry
	// (16-byte key, 8-byte value, map overhead) for budget accounting.
	reactionSeqRecordApproxBytes = 48
)

type Config struct {
	MaxBytes           int64
	HistoryMaxBytes    int64
	HistoryStreamsMax  int
	ImageCacheMaxBytes int64
	ImageCacheTTL      time.Duration
}

func (c Config) withDefaults() Config {
	if c.MaxBytes <= 0 {
		c.MaxBytes = defaultMaxBytes
	}
	if c.HistoryMaxBytes <= 0 {
		c.HistoryMaxBytes = defaultHistoryMaxBytes
	}
	if c.HistoryStreamsMax <= 0 {
		c.HistoryStreamsMax = defaultHistoryStreamsMax
	}
	if c.ImageCacheMaxBytes <= 0 {
		c.ImageCacheMaxBytes = defaultImageCacheMaxBytes
	}
	if c.ImageCacheTTL <= 0 {
		c.ImageCacheTTL = defaultImageCacheTTL
	}

	return c
}

type Stores struct {
	conversations *ConversationStore
	images        *ImageStore
}

func New(cfg Config, logger *slog.Logger) *Stores {
	cfg = cfg.withDefaults()
	if logger == nil {
		logger = slog.Default()
	}
	budget := newBudgetTracker(cfg.MaxBytes, logger)

	return &Stores{
		conversations: newConversationStore(cfg, logger.With("bucket", "conversation"), budget),
		images:        newImageStore(cfg, logger.With("bucket", "image_cache"), budget),
	}
}

func (s *Stores) Conversations() state.ConversationStore {
	return s.conversations
}

func (s *Stores) Images() state.ImageStore {
	return s.images
}

type conversationBucket struct {
	scope       state.ConversationScope
	messages    []state.Message
	searchIndex *conversationSearchIndex
	// lastSeq is the last sequence number assigned in this stream; the next
	// append gets lastSeq+1. It survives head trims and dies with the stream.
	lastSeq int64
	// earlierSummary is the committed summary (it exists iff non-empty) and
	// summarizedThrough the Seq of the last message it covers.
	earlierSummary    string
	summarizedThrough int64
	// summaryLost records that a commit skipped messages after the previous
	// summary's coverage: they were trimmed before any summary covered them.
	// It is cleared with the summary.
	summaryLost   bool
	bytes         int64
	lastUpdatedAt time.Time
	// revision is the raw-history version: reaction changes and summary
	// commits bump it so in-flight summary generation commits only when the
	// source it rendered from is unchanged. Head trims do not: coverage is
	// tracked by sequence number, so a trim cannot misalign a summary.
	revision int64
	// reactionSeq tracks the newest applied reaction update per (message,
	// user) so stale out-of-order updates are rejected; reaction updates are
	// dispatched concurrently and do not preserve Telegram's arrival order.
	// Records for trimmed-away messages are pruned, and the remaining ones
	// count toward bucket bytes so long chats cannot grow them unbounded.
	reactionSeq      map[reactionSeqKey]int64
	reactionSeqBytes int64
	// reactionSeqPeak is the high-water record count since the map was last
	// allocated or rebuilt. Go maps keep their backing storage on delete,
	// so the prune in trimBucketHead compares survivors against this peak —
	// not against the previous call's size, which incremental trims would
	// never cross — to decide when a rebuild actually releases storage.
	reactionSeqPeak int
	// searchURLs are recent URLs returned by web search and feed tools, newest
	// last. They live and die with the stream and count toward its bytes.
	searchURLs []string
}

// reactionSeqKey identifies the reacting user within one Telegram message.
type reactionSeqKey struct {
	messageID int64
	userID    int64
}

type ConversationStore struct {
	mu sync.RWMutex

	logger           *slog.Logger
	budget           *budgetTracker
	maxBytes         int64
	maxStreams       int
	totalBytes       int64
	streams          map[string]*conversationBucket
	streamOrder      []string
	chatIndex        map[int64]map[string]struct{}
	topicIndex       map[int64]map[string]struct{}
	userIndex        map[int64]map[string]struct{}
	featureTypeIndex map[string]map[string]struct{}
	// lastRevision is the last revision handed out; revisions are unique
	// store-wide, so a stale commit can never match a recreated stream.
	lastRevision int64
	// ids is the chat-wide dedupe index: chat ID -> positive Telegram message
	// ID -> key of the stream retaining it. idsPeak is the per-chat high-water
	// record count used to decide when a prune rebuilds the map.
	ids     map[int64]map[int]string
	idsPeak map[int64]int
	// counters is the monotonic part of Stats, guarded by mu.
	counters conversationCounters
}

func newConversationStore(cfg Config, logger *slog.Logger, budget *budgetTracker) *ConversationStore {
	return &ConversationStore{
		logger:           logger,
		budget:           budget,
		maxBytes:         cfg.HistoryMaxBytes,
		maxStreams:       cfg.HistoryStreamsMax,
		streams:          make(map[string]*conversationBucket),
		streamOrder:      make([]string, 0, cfg.HistoryStreamsMax),
		chatIndex:        make(map[int64]map[string]struct{}),
		topicIndex:       make(map[int64]map[string]struct{}),
		userIndex:        make(map[int64]map[string]struct{}),
		featureTypeIndex: make(map[string]map[string]struct{}),
		ids:              make(map[int64]map[int]string),
		idsPeak:          make(map[int64]int),
		// A random start keeps revisions from a previous process from matching.
		lastRevision: rand.Int64N(1 << 40), //nolint:gosec // revision seed, not a secret
	}
}

// nextRevision returns a revision no stream has had before. It starts above 0,
// which a missing stream reports. Callers hold s.mu.
func (s *ConversationStore) nextRevision() int64 {
	s.lastRevision++

	return s.lastRevision
}

func (s *ConversationStore) AppendMessage(ctx context.Context, scope state.ConversationScope, msg state.Message) (state.AppendResult, error) {
	if err := ctx.Err(); err != nil {
		return state.AppendResult{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// A positive message ID is unique per chat, whatever the topic: a repeat
	// changes nothing, not even the stream order or a stream's revision.
	if msg.MessageID > 0 {
		if _, present := s.lookupMessageID(scope.ChatID, msg.MessageID); present {
			return state.AppendResult{Status: state.AppendAlreadyPresent}, nil
		}
	}

	key := scopeKey(scope)
	bucket, ok := s.streams[key]
	if !ok {
		bucket = &conversationBucket{scope: scope, revision: s.nextRevision()}
		s.streams[key] = bucket
		s.streamOrder = append(s.streamOrder, key)
		s.addStreamIndex(scope, key)
	}

	msg.ChatID = scope.ChatID
	msg.TopicID = scope.TopicID
	bucket.lastSeq++
	msg.Seq = bucket.lastSeq
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = time.Now().UTC()
	}

	cloned := cloneMessage(msg)
	bucket.messages = append(bucket.messages, cloned)
	size := messageApproxBytes(cloned)
	if bucket.searchIndex == nil {
		bucket.searchIndex = buildSearchIndex(nil)
	}
	beforeSearchBytes := bucket.searchIndex.bytes
	bucket.searchIndex.appendMessage(len(bucket.messages)-1, cloned)
	size += bucket.searchIndex.bytes - beforeSearchBytes
	if msg.MessageID > 0 {
		s.addMessageID(scope.ChatID, msg.MessageID, key)
		size += messageIDRecordApproxBytes
	}
	bucket.bytes += size
	bucket.lastUpdatedAt = time.Now().UTC()
	s.totalBytes += size
	s.addUserIndex(key, cloned)
	s.touchStreamOrder(key)
	s.evictIfNeeded()
	s.budget.Set("conversation", s.totalBytes)

	return state.AppendResult{Status: state.AppendStored}, nil
}

// Snapshot returns a copy of the scope's whole raw history and summary state;
// a scope without a conversation yields an empty snapshot with Revision 0. It
// is a debugging and test aid of this type only: it is not part of
// state.ConversationStore, and no reply or tool call may depend on it.
func (s *ConversationStore) Snapshot(ctx context.Context, scope state.ConversationScope) (state.ConversationSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return state.ConversationSnapshot{}, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	bucket, ok := s.streams[scopeKey(scope)]
	if !ok {
		return state.ConversationSnapshot{Messages: make([]state.Message, 0)}, nil
	}

	result := state.ConversationSnapshot{
		Messages:          cloneMessages(bucket.messages),
		EarlierSummary:    bucket.earlierSummary,
		SummarizedThrough: bucket.summarizedThrough,
		Gap:               bucket.hasGap(),
		MessageCount:      len(bucket.messages),
		ApproxBytes:       bucket.bytes,
		LastUpdatedAtUTC:  bucket.lastUpdatedAt,
		Revision:          bucket.revision,
	}

	return result, nil
}

// firstRetainedSeq is the Seq of the oldest retained message, or the next
// number to assign when nothing is retained.
func (b *conversationBucket) firstRetainedSeq() int64 {
	if len(b.messages) == 0 {
		return b.lastSeq + 1
	}

	return b.messages[0].Seq
}

// hasGap reports whether messages after the summary's coverage were lost
// before any summary covered them.
func (b *conversationBucket) hasGap() bool {
	if b.earlierSummary == "" {
		return false
	}

	return b.summaryLost || b.firstRetainedSeq() > b.summarizedThrough+1
}

func (s *ConversationStore) SetEarlierSummary(ctx context.Context, scope state.ConversationScope, commit state.SummaryCommit) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if commit.Text == "" || commit.FromSeq < 1 || commit.FromSeq > commit.ThroughSeq {
		return state.ErrInvalid
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	key := scopeKey(scope)
	bucket, ok := s.streams[key]
	if !ok {
		// No lazy bucket creation: the stream is gone (reset or eviction)
		// and committing would resurrect a summary with no history behind it.
		s.counters.summaryRejections++

		return state.ErrStale
	}
	if commit.Revision != bucket.revision {
		// The raw history changed while the summary was being generated;
		// keep the summary cleared rather than restoring stale derived state.
		s.logger.Debug("rejecting summary commit for changed history",
			"chat_id", scope.ChatID, "topic_id", scope.TopicID,
			"commit_revision", commit.Revision, "current_revision", bucket.revision)
		s.counters.summaryRejections++

		return state.ErrStale
	}
	if commit.ThroughSeq > bucket.lastSeq {
		return state.ErrInvalid
	}
	if commit.ThroughSeq <= bucket.summarizedThrough {
		// Another commit already covers this range.
		s.counters.summaryRejections++

		return state.ErrStale
	}

	// Skipping messages after an existing summary's coverage means they were
	// trimmed uncovered. The first summary of a stream, or a rebuild after a
	// reaction cleared the summary, covers from wherever retention starts and
	// loses nothing it ever had.
	if bucket.earlierSummary != "" && commit.FromSeq > bucket.summarizedThrough+1 {
		bucket.summaryLost = true
	}

	oldSize := int64(len(bucket.earlierSummary))
	newSize := int64(len(commit.Text))
	bucket.earlierSummary = commit.Text
	bucket.summarizedThrough = commit.ThroughSeq
	bucket.revision = s.nextRevision()
	s.counters.summaryCommits++
	bucket.lastUpdatedAt = time.Now().UTC()
	bucket.bytes += newSize - oldSize
	s.totalBytes += newSize - oldSize
	s.touchStreamOrder(key)
	s.evictIfNeeded()
	s.budget.Set("conversation", s.totalBytes)

	return nil
}

func (s *ConversationStore) SetMessageReactions(ctx context.Context, chatID int64, messageID int, userID int64, updateSeq int64, reactions []state.Reaction) (state.ReactionResult, error) {
	if err := ctx.Err(); err != nil {
		return state.ReactionResult{}, err
	}

	if messageID <= 0 {
		return state.ReactionResult{Status: state.ReactionTargetMissing}, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	key, indexed := s.lookupMessageID(chatID, messageID)
	if !indexed {
		return state.ReactionResult{Status: state.ReactionTargetMissing}, nil
	}
	bucket, ok := s.streams[key]
	if !ok {
		return state.ReactionResult{Status: state.ReactionTargetMissing}, nil
	}

	// The index names the one stream retaining the ID; scanning that stream
	// backwards finds the message fastest, as reactions overwhelmingly land on
	// recent replies.
	for i := len(bucket.messages) - 1; i >= 0; i-- {
		msg := &bucket.messages[i]
		if msg.MessageID != messageID || !msg.IsMe {
			continue
		}

		// Reaction updates are dispatched concurrently, so arrival order is
		// not update order: reject anything not newer than the last applied
		// change for this user and message (also covers removals, whose
		// empty result carries the sequence instead).
		seqKey := reactionSeqKey{messageID: int64(messageID), userID: userID}
		if lastSeq, tracked := bucket.reactionSeq[seqKey]; tracked && updateSeq <= lastSeq {
			s.logger.Debug("rejecting stale reaction update",
				"chat_id", chatID, "message_id", messageID,
				"update_seq", updateSeq, "last_seq", lastSeq)

			return state.ReactionResult{Status: state.ReactionStale}, nil
		}

		now := time.Now().UTC()
		kept := make([]state.Reaction, 0, len(msg.Reactions)+len(reactions))
		for _, existing := range msg.Reactions {
			if existing.UserID != userID {
				kept = append(kept, existing)
			}
		}
		for _, reaction := range reactions {
			reaction.UpdatedAt = now
			kept = append(kept, reaction)
		}

		before := messageApproxBytes(*msg)
		msg.Reactions = kept
		after := messageApproxBytes(*msg)
		bucket.bytes += after - before
		s.totalBytes += after - before

		if bucket.reactionSeq == nil {
			bucket.reactionSeq = make(map[reactionSeqKey]int64)
		}
		bucket.reactionSeq[seqKey] = updateSeq
		if size := len(bucket.reactionSeq); size > bucket.reactionSeqPeak {
			bucket.reactionSeqPeak = size
		}
		seqBytes := int64(len(bucket.reactionSeq)) * reactionSeqRecordApproxBytes
		bucket.bytes += seqBytes - bucket.reactionSeqBytes
		s.totalBytes += seqBytes - bucket.reactionSeqBytes
		bucket.reactionSeqBytes = seqBytes

		// A reaction change on an already-summarized message makes the
		// cached summary stale (it embeds the old reaction rendering), so
		// drop it and let the next summarization rebuild from raw history.
		if msg.Seq <= bucket.summarizedThrough {
			s.clearBucketSummary(bucket)
		}
		// Any applied reaction change can invalidate in-flight summary
		// generation, so bump the revision to reject its commit.
		bucket.revision = s.nextRevision()

		bucket.lastUpdatedAt = now
		s.touchStreamOrder(key)
		s.evictIfNeeded()
		s.budget.Set("conversation", s.totalBytes)

		return state.ReactionResult{Status: state.ReactionApplied}, nil
	}

	return state.ReactionResult{Status: state.ReactionTargetMissing}, nil
}

// SetBotReaction records the bot's own reaction on a user message in the
// exact conversation scope of the triggering message. See the
// ConversationStore interface for the contract.
func (s *ConversationStore) SetBotReaction(ctx context.Context, scope state.ConversationScope, messageID int, reaction state.Reaction) (state.ReactionResult, error) {
	if err := ctx.Err(); err != nil {
		return state.ReactionResult{}, err
	}

	if messageID <= 0 {
		return state.ReactionResult{Status: state.ReactionTargetMissing}, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	bucket, ok := s.streams[scopeKey(scope)]
	if !ok {
		return state.ReactionResult{Status: state.ReactionTargetMissing}, nil
	}

	// Telegram message IDs are unique per chat, so scanning backwards finds
	// the target fastest: the triggering message is almost always recent.
	for i := len(bucket.messages) - 1; i >= 0; i-- {
		msg := &bucket.messages[i]
		if msg.MessageID != messageID || msg.IsMe {
			continue
		}

		// Recording the identical reaction again must not create duplicate
		// entries or churn accounting/summaries.
		for _, existing := range msg.Reactions {
			if existing.UserID == reaction.UserID &&
				existing.Emoji == reaction.Emoji &&
				existing.Name == reaction.Name &&
				existing.Username == reaction.Username {
				return state.ReactionResult{Status: state.ReactionUnchanged}, nil
			}
		}

		now := time.Now().UTC()
		kept := make([]state.Reaction, 0, len(msg.Reactions)+1)
		for _, existing := range msg.Reactions {
			if existing.UserID != reaction.UserID {
				kept = append(kept, existing)
			}
		}
		reaction.UpdatedAt = now
		kept = append(kept, reaction)

		before := messageApproxBytes(*msg)
		msg.Reactions = kept
		after := messageApproxBytes(*msg)
		bucket.bytes += after - before
		s.totalBytes += after - before

		// Unlike the incoming path there is no reactionSeq accounting: the
		// bot never observes its own reactions, so there is no Telegram
		// update sequence to track and no fake IDs are invented.

		// A reaction change on an already-summarized message makes the
		// cached summary stale (it embeds the old reaction rendering), so
		// drop it and let the next summarization rebuild from raw history.
		if msg.Seq <= bucket.summarizedThrough {
			s.clearBucketSummary(bucket)
		}
		// Any applied reaction change can invalidate in-flight summary
		// generation, so bump the revision to reject its commit.
		bucket.revision = s.nextRevision()

		bucket.lastUpdatedAt = now
		s.touchStreamOrder(scopeKey(scope))
		s.evictIfNeeded()
		s.budget.Set("conversation", s.totalBytes)

		return state.ReactionResult{Status: state.ReactionApplied}, nil
	}

	return state.ReactionResult{Status: state.ReactionTargetMissing}, nil
}

func (s *ConversationStore) Reset(ctx context.Context, scope state.ConversationScope) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeStream(scopeKey(scope))
	s.budget.Set("conversation", s.totalBytes)

	return nil
}

func (s *ConversationStore) ResetChat(ctx context.Context, chatID int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	keys := s.chatIndex[chatID]
	for key := range keys {
		s.removeStream(key)
	}
	s.budget.Set("conversation", s.totalBytes)

	return nil
}

func (s *ConversationStore) addStreamIndex(scope state.ConversationScope, key string) {
	addIndexKey(s.chatIndex, scope.ChatID, key)
	addIndexKey(s.topicIndex, topicIndexKey(scope), key)
	addStringIndexKey(s.featureTypeIndex, "conversation", key)
}

func (s *ConversationStore) addUserIndex(key string, msg state.Message) {
	if msg.FromID != 0 {
		addIndexKey(s.userIndex, msg.FromID, key)
	}
	if msg.ReplyTo != nil {
		s.addUserIndex(key, *msg.ReplyTo)
	}
}

func (s *ConversationStore) dropUserIndex(key string, msg state.Message) {
	if msg.FromID != 0 {
		dropIndexKey(s.userIndex, msg.FromID, key)
	}
	if msg.ReplyTo != nil {
		s.dropUserIndex(key, *msg.ReplyTo)
	}
}

func (s *ConversationStore) removeStream(key string) {
	bucket, ok := s.streams[key]
	if !ok {
		return
	}

	delete(s.streams, key)
	s.totalBytes -= bucket.bytes
	for _, msg := range bucket.messages {
		s.dropUserIndex(key, msg)
		if msg.MessageID > 0 {
			s.dropMessageID(bucket.scope.ChatID, msg.MessageID, key)
		}
	}
	dropIndexKey(s.chatIndex, bucket.scope.ChatID, key)
	dropIndexKey(s.topicIndex, topicIndexKey(bucket.scope), key)
	dropStringIndexKey(s.featureTypeIndex, "conversation", key)
	s.removeFromOrder(key)
}

func (s *ConversationStore) removeFromOrder(key string) {
	for i, current := range s.streamOrder {
		if current == key {
			s.streamOrder = append(s.streamOrder[:i], s.streamOrder[i+1:]...)

			return
		}
	}
}

func (s *ConversationStore) touchStreamOrder(key string) {
	s.removeFromOrder(key)
	s.streamOrder = append(s.streamOrder, key)
}

func (s *ConversationStore) evictIfNeeded() {
	for len(s.streams) > s.maxStreams {
		s.evictOldestStream("stream_count_limit")
	}

	for s.totalBytes > s.maxBytes && len(s.streamOrder) > 0 {
		oldest := s.streamOrder[0]
		bucket := s.streams[oldest]
		if bucket == nil {
			s.removeFromOrder(oldest)

			continue
		}
		if s.tryTrimOversizedStream(oldest, bucket) {
			continue
		}

		s.evictOldestStream("history_byte_limit")
	}
}

func (s *ConversationStore) tryTrimOversizedStream(key string, bucket *conversationBucket) bool {
	if len(bucket.messages) == 0 {
		return false
	}
	if len(s.streams) > 1 && bucket.bytes <= s.maxBytes {
		return false
	}

	beforeBytes := bucket.bytes
	trimmed := 0
	for s.totalBytes > s.maxBytes && len(bucket.messages) > 0 {
		s.trimBucketHead(key, bucket)
		trimmed++
	}
	if trimmed == 0 {
		return false
	}

	s.logger.Warn(
		"trimming conversation stream head",
		"chat_id", bucket.scope.ChatID,
		"topic_id", bucket.scope.TopicID,
		"trimmed_messages", trimmed,
		"bytes_before", beforeBytes,
		"bytes_after", bucket.bytes,
	)

	return s.totalBytes <= s.maxBytes
}

func (s *ConversationStore) trimBucketHead(key string, bucket *conversationBucket) {
	if len(bucket.messages) == 0 {
		return
	}

	removed := bucket.messages[0]
	bucket.messages = bucket.messages[1:]
	s.counters.trimmedMessages++
	size := messageApproxBytes(removed)
	if bucket.searchIndex != nil {
		beforeSearchBytes := bucket.searchIndex.bytes
		bucket.searchIndex = buildSearchIndex(bucket.messages)
		size += beforeSearchBytes - bucket.searchIndex.bytes
	}
	// Prune reaction sequence records for the trimmed message so the map
	// cannot grow past the surviving messages, and keep its size accounted.
	// Go maps do not return their backing storage on delete, so the survivors
	// are compared against the high-water size since the last allocation:
	// incremental one-message trims would never cross a per-call threshold,
	// letting the original allocation stay retained outside the byte
	// accounting below.
	if len(bucket.reactionSeq) > 0 {
		for seqKey := range bucket.reactionSeq {
			if seqKey.messageID == int64(removed.MessageID) {
				delete(bucket.reactionSeq, seqKey)
			}
		}
		if remaining := len(bucket.reactionSeq); remaining*2 <= bucket.reactionSeqPeak {
			if remaining == 0 {
				bucket.reactionSeq = nil
			} else {
				kept := make(map[reactionSeqKey]int64, remaining)
				for seqKey, seq := range bucket.reactionSeq {
					kept[seqKey] = seq
				}
				bucket.reactionSeq = kept
			}
			bucket.reactionSeqPeak = remaining
		}
	}
	seqBytes := int64(len(bucket.reactionSeq)) * reactionSeqRecordApproxBytes
	size += bucket.reactionSeqBytes - seqBytes
	bucket.reactionSeqBytes = seqBytes
	bucket.bytes -= size
	s.totalBytes -= size
	bucket.lastUpdatedAt = time.Now().UTC()
	s.dropUserIndex(key, removed)
	if removed.MessageID > 0 {
		// The record's bytes were charged to the bucket on append.
		s.dropMessageID(bucket.scope.ChatID, removed.MessageID, key)
		bucket.bytes -= messageIDRecordApproxBytes
		s.totalBytes -= messageIDRecordApproxBytes
	}
	// The summary and the revision stay: coverage is tracked by sequence
	// number, so the summary still covers what it covered, and a trim of
	// uncovered messages shows up as a gap (see hasGap).
}

func (s *ConversationStore) clearBucketSummary(bucket *conversationBucket) {
	if bucket.earlierSummary == "" && bucket.summarizedThrough == 0 && !bucket.summaryLost {
		return
	}

	oldSize := int64(len(bucket.earlierSummary))
	bucket.earlierSummary = ""
	bucket.summarizedThrough = 0
	bucket.summaryLost = false
	bucket.bytes -= oldSize
	s.totalBytes -= oldSize
}

func (s *ConversationStore) evictOldestStream(reason string) {
	if len(s.streamOrder) == 0 {
		return
	}

	oldest := s.streamOrder[0]
	s.streamOrder = s.streamOrder[1:]
	bucket := s.streams[oldest]
	if bucket != nil {
		s.counters.streamEvictions++
		s.logger.Warn("evicting conversation stream", "reason", reason, "chat_id", bucket.scope.ChatID, "topic_id", bucket.scope.TopicID)
	}
	s.removeStream(oldest)
}

type imageEntry struct {
	key        string
	desc       string
	expiresAt  time.Time
	bytes      int64
	lastAccess time.Time
}

type ImageStore struct {
	mu sync.RWMutex

	logger           *slog.Logger
	budget           *budgetTracker
	maxBytes         int64
	ttl              time.Duration
	totalBytes       int64
	items            map[string]*imageEntry
	order            []string
	featureTypeIndex map[string]map[string]struct{}
	// counters is the monotonic part of Stats, guarded by mu.
	counters imageCounters
}

func newImageStore(cfg Config, logger *slog.Logger, budget *budgetTracker) *ImageStore {
	return &ImageStore{
		logger:           logger,
		budget:           budget,
		maxBytes:         cfg.ImageCacheMaxBytes,
		ttl:              cfg.ImageCacheTTL,
		items:            make(map[string]*imageEntry),
		order:            make([]string, 0),
		featureTypeIndex: map[string]map[string]struct{}{"image_cache": {}},
	}
}

func (s *ImageStore) Get(ctx context.Context, imageMeta *state.ImageMeta) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}

	key := imageMeta.CacheKey()
	if key == "" {
		return "", false, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeExpiredLocked(time.Now().UTC())

	description, ok := s.lookupLocked(key)

	return description, ok, nil
}

func (s *ImageStore) GetMany(ctx context.Context, imageMetas []*state.ImageMeta) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	found := make(map[string]string)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeExpiredLocked(time.Now().UTC())

	for _, imageMeta := range imageMetas {
		key := imageMeta.CacheKey()
		if key == "" {
			continue
		}
		if description, ok := s.lookupLocked(key); ok {
			found[key] = description
		}
	}

	return found, nil
}

// lookupLocked reads one entry and counts the lookup. The caller holds s.mu
// and has removed the expired entries.
func (s *ImageStore) lookupLocked(key string) (string, bool) {
	entry, ok := s.items[key]
	if !ok {
		s.counters.misses++

		return "", false
	}

	s.counters.hits++
	entry.lastAccess = time.Now().UTC()

	return entry.desc, true
}

func (s *ImageStore) Set(ctx context.Context, imageMeta *state.ImageMeta, description string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	key := imageMeta.CacheKey()
	if key == "" {
		return nil
	}

	now := time.Now().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	s.removeExpiredLocked(now)

	if existing, ok := s.items[key]; ok {
		s.totalBytes -= existing.bytes
		existing.desc = description
		existing.bytes = int64(len(key) + len(description))
		existing.expiresAt = now.Add(s.ttl)
		existing.lastAccess = now
		s.totalBytes += existing.bytes
		s.touchOrder(key)
	} else {
		entry := &imageEntry{
			key:        key,
			desc:       description,
			expiresAt:  now.Add(s.ttl),
			lastAccess: now,
			bytes:      int64(len(key) + len(description)),
		}
		s.items[key] = entry
		s.totalBytes += entry.bytes
		s.order = append(s.order, key)
	}

	addStringIndexKey(s.featureTypeIndex, "image_cache", key)
	for s.totalBytes > s.maxBytes && len(s.order) > 0 {
		s.evictOldestLocked("image_cache_byte_limit")
	}
	s.budget.Set("image_cache", s.totalBytes)

	return nil
}

func (s *ImageStore) removeExpiredLocked(now time.Time) {
	for key, entry := range s.items {
		if now.After(entry.expiresAt) {
			s.totalBytes -= entry.bytes
			delete(s.items, key)
			dropStringIndexKey(s.featureTypeIndex, "image_cache", key)
			s.removeOrderKey(key)
		}
	}
	s.budget.Set("image_cache", s.totalBytes)
}

func (s *ImageStore) evictOldestLocked(reason string) {
	if len(s.order) == 0 {
		return
	}

	key := s.order[0]
	s.order = s.order[1:]
	entry, ok := s.items[key]
	if !ok {
		return
	}

	delete(s.items, key)
	dropStringIndexKey(s.featureTypeIndex, "image_cache", key)
	s.totalBytes -= entry.bytes
	s.counters.evictions++
	s.logger.Warn("evicting image cache entry", "reason", reason, "freed_bytes", entry.bytes, "entries", len(s.items))
}

func (s *ImageStore) touchOrder(key string) {
	s.removeOrderKey(key)
	s.order = append(s.order, key)
}

func (s *ImageStore) removeOrderKey(key string) {
	for i, current := range s.order {
		if current == key {
			s.order = append(s.order[:i], s.order[i+1:]...)

			return
		}
	}
}

func scopeKey(scope state.ConversationScope) string {
	return timeKeyPart(scope.ChatID) + ":" + timeKeyPart(int64(scope.TopicID))
}

func timeKeyPart(v int64) string {
	return strconv.FormatInt(v, 10)
}

func topicIndexKey(scope state.ConversationScope) int64 {
	return (scope.ChatID << 32) ^ int64(scope.TopicID)
}

func addIndexKey(index map[int64]map[string]struct{}, idx int64, key string) {
	if _, ok := index[idx]; !ok {
		index[idx] = make(map[string]struct{})
	}
	index[idx][key] = struct{}{}
}

func dropIndexKey(index map[int64]map[string]struct{}, idx int64, key string) {
	keys := index[idx]
	if keys == nil {
		return
	}
	delete(keys, key)
	if len(keys) == 0 {
		delete(index, idx)
	}
}

func addStringIndexKey(index map[string]map[string]struct{}, idx, key string) {
	if _, ok := index[idx]; !ok {
		index[idx] = make(map[string]struct{})
	}
	index[idx][key] = struct{}{}
}

func dropStringIndexKey(index map[string]map[string]struct{}, idx, key string) {
	keys := index[idx]
	if keys == nil {
		return
	}
	delete(keys, key)
	if len(keys) == 0 {
		delete(index, idx)
	}
}

func cloneMessages(messages []state.Message) []state.Message {
	if len(messages) == 0 {
		return make([]state.Message, 0)
	}

	result := make([]state.Message, 0, len(messages))
	for _, msg := range messages {
		result = append(result, cloneMessage(msg))
	}

	return result
}

func cloneMessage(msg state.Message) state.Message {
	cloned := msg
	if msg.ReplyTo != nil {
		reply := cloneMessage(*msg.ReplyTo)
		cloned.ReplyTo = &reply
	}
	if msg.ImageMeta != nil {
		meta := *msg.ImageMeta
		cloned.ImageMeta = &meta
	}
	if msg.Attachment != nil {
		attachment := *msg.Attachment
		cloned.Attachment = &attachment
	}
	if msg.Reactions != nil {
		cloned.Reactions = make([]state.Reaction, len(msg.Reactions))
		copy(cloned.Reactions, msg.Reactions)
	}

	return cloned
}

func messageApproxBytes(msg state.Message) int64 {
	size := int64(len(msg.Name) + len(msg.Username) + len(msg.Text) + len(msg.Image) + 64)
	if msg.ImageMeta != nil {
		size += int64(len(msg.ImageMeta.FileID) + len(msg.ImageMeta.FileUniqueID) + 32)
	}
	if msg.Attachment != nil {
		size += int64(len(msg.Attachment.Kind) + len(msg.Attachment.Label) + 16)
	}
	for _, reaction := range msg.Reactions {
		size += int64(len(reaction.Name) + len(reaction.Username) + len(reaction.Emoji) + 48)
	}
	if msg.ReplyTo != nil {
		size += messageApproxBytes(*msg.ReplyTo)
	}

	return size
}

type budgetTracker struct {
	mu      sync.Mutex
	max     int64
	logger  *slog.Logger
	current map[string]int64
}

func newBudgetTracker(maxBytes int64, logger *slog.Logger) *budgetTracker {
	return &budgetTracker{
		max:     maxBytes,
		logger:  logger.With("bucket", "global_budget"),
		current: make(map[string]int64),
	}
}

func (b *budgetTracker) Set(name string, value int64) {
	if b == nil || b.max <= 0 {
		return
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	b.current[name] = value
	var total int64
	for _, current := range b.current {
		total += current
	}
	if total > b.max {
		b.logger.Warn("state soft limit exceeded", "max_bytes", b.max, "current_bytes", total)
	}
}

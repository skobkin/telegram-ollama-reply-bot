package memory

import (
	"context"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

// conversationCounters are the monotonic counters of ConversationStats. They
// only ever grow, count events and carry no content, and are guarded by the
// store's mutex.
type conversationCounters struct {
	streamEvictions   int64
	trimmedMessages   int64
	summaryCommits    int64
	summaryRejections int64
}

// imageCounters are the monotonic counters of ImageStats, guarded by the
// store's mutex.
type imageCounters struct {
	hits      int64
	misses    int64
	evictions int64
}

// Stats returns content-free aggregates: sizes and counters, never a scope,
// key or text.
func (s *ConversationStore) Stats(ctx context.Context) (state.ConversationStats, error) {
	if err := ctx.Err(); err != nil {
		return state.ConversationStats{}, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	messages := 0
	for _, bucket := range s.streams {
		messages += len(bucket.messages)
	}

	return state.ConversationStats{
		Streams:           len(s.streams),
		Messages:          messages,
		ApproxBytes:       s.totalBytes,
		StreamEvictions:   s.counters.streamEvictions,
		TrimmedMessages:   s.counters.trimmedMessages,
		SummaryCommits:    s.counters.summaryCommits,
		SummaryRejections: s.counters.summaryRejections,
	}, nil
}

// Stats returns content-free aggregates: sizes and counters, never a key or a
// description. Expired entries are dropped first, so Entries is what a lookup
// would find.
func (s *ImageStore) Stats(ctx context.Context) (state.ImageStats, error) {
	if err := ctx.Err(); err != nil {
		return state.ImageStats{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeExpiredLocked(time.Now().UTC())

	return state.ImageStats{
		Entries:     len(s.items),
		ApproxBytes: s.totalBytes,
		Hits:        s.counters.hits,
		Misses:      s.counters.misses,
		Evictions:   s.counters.evictions,
	}, nil
}

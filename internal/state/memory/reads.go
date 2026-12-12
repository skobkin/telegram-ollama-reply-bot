package memory

import (
	"context"
	"sort"

	"telegram-ollama-reply-bot/internal/state"
)

// Overview returns the scope's retention and summary state without any message
// text. See state.ConversationStore for the contract.
func (s *ConversationStore) Overview(ctx context.Context, scope state.ConversationScope) (state.Overview, error) {
	if err := ctx.Err(); err != nil {
		return state.Overview{}, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	bucket, ok := s.streams[scopeKey(scope)]
	if !ok {
		return state.Overview{}, nil
	}

	return bucket.overview(), nil
}

// ReadTail returns the context view selected by q with its overview, read
// under one lock. See state.ConversationStore for the contract.
func (s *ConversationStore) ReadTail(ctx context.Context, scope state.ConversationScope, q state.TailQuery) (state.Tail, error) {
	if err := ctx.Err(); err != nil {
		return state.Tail{}, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	bucket, ok := s.streams[scopeKey(scope)]
	if !ok {
		return state.Tail{Messages: make([]state.Message, 0)}, nil
	}

	start := bucket.view().TailStart(q)

	return state.Tail{Overview: bucket.overview(), Summary: bucket.earlierSummary, Messages: cloneMessages(bucket.messages[start:])}, nil
}

// ReadRange returns the retained messages after afterSeq, at most limit and
// never more than state.MaxReadMessages, with the overview they were read
// with. See state.ConversationStore for the contract.
func (s *ConversationStore) ReadRange(ctx context.Context, scope state.ConversationScope, afterSeq int64, limit int) (state.Range, error) {
	if err := ctx.Err(); err != nil {
		return state.Range{}, err
	}
	if limit < 1 || limit > state.MaxReadMessages {
		limit = state.MaxReadMessages
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	bucket, ok := s.streams[scopeKey(scope)]
	if !ok {
		return state.Range{Messages: make([]state.Message, 0)}, nil
	}

	// Retained sequence numbers increase with position.
	start := sort.Search(len(bucket.messages), func(i int) bool { return bucket.messages[i].Seq > afterSeq })
	end := min(start+limit, len(bucket.messages))

	return state.Range{Overview: bucket.overview(), Summary: bucket.earlierSummary, Messages: cloneMessages(bucket.messages[start:end])}, nil
}

// view is the bucket's summary state over its retained messages, for the
// shared index helpers of state.ConversationSnapshot. It shares the bucket's
// slice: callers hold s.mu and copy what they return.
func (b *conversationBucket) view() state.ConversationSnapshot {
	return state.ConversationSnapshot{
		Messages:          b.messages,
		EarlierSummary:    b.earlierSummary,
		SummarizedThrough: b.summarizedThrough,
	}
}

func (b *conversationBucket) overview() state.Overview {
	result := state.Overview{
		Retained:          retainedInfo(b.messages),
		HasSummary:        b.earlierSummary != "",
		SummarizedThrough: b.summarizedThrough,
		Unsummarized:      len(b.messages) - b.view().UnsummarizedStart(),
		Revision:          b.revision,
		Gap:               b.hasGap(),
	}
	if len(b.messages) > 0 {
		result.FirstSeq = b.messages[0].Seq
		result.LastSeq = b.messages[len(b.messages)-1].Seq
	}

	return result
}

// retainedInfo counts the messages and finds their earliest and latest
// CreatedAt. With any time unknown, exact bounds cannot be asserted, so both
// stay zero.
func retainedInfo(messages []state.Message) state.RetainedInfo {
	result := state.RetainedInfo{Count: len(messages)}
	for _, message := range messages {
		at := message.CreatedAt
		if at.IsZero() {
			return state.RetainedInfo{Count: len(messages)}
		}
		if result.Oldest.IsZero() || at.Before(result.Oldest) {
			result.Oldest = at.UTC()
		}
		if result.Newest.IsZero() || at.After(result.Newest) {
			result.Newest = at.UTC()
		}
	}

	return result
}

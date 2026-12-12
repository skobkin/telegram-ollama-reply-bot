package memory

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"telegram-ollama-reply-bot/internal/state"
)

// This file holds the bounded lookups tools and quotes use instead of a full
// history read. Every result is a copy and at most state.MaxReadMessages long.

// boundedLimit applies the store cap: a limit below 1 or above the cap asks
// for the cap.
func boundedLimit(limit int) int {
	if limit < 1 || limit > state.MaxReadMessages {
		return state.MaxReadMessages
	}

	return limit
}

// GetMessages returns the retained messages with the given IDs in the order
// asked. See state.ConversationStore for the contract.
func (s *ConversationStore) GetMessages(ctx context.Context, scope state.ConversationScope, ids []int) ([]state.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(ids) > state.MaxReadMessages {
		ids = ids[:state.MaxReadMessages]
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]state.Message, 0, len(ids))
	bucket, ok := s.streams[scopeKey(scope)]
	if !ok {
		return result, nil
	}

	// Positive message IDs are unique per chat, so one pass finds each.
	positions := make(map[int]int, len(ids))
	for _, id := range ids {
		if id > 0 {
			positions[id] = -1
		}
	}
	for i, msg := range bucket.messages {
		if _, wanted := positions[msg.MessageID]; wanted && msg.MessageID > 0 {
			positions[msg.MessageID] = i
		}
	}
	for _, id := range ids {
		if position, found := positions[id]; found && position >= 0 {
			result = append(result, cloneMessage(bucket.messages[position]))
		}
	}

	return result, nil
}

// GetMessageWindow returns a retained message with its neighbours by message
// ID. See state.ConversationStore and state.Window for the contract.
func (s *ConversationStore) GetMessageWindow(ctx context.Context, scope state.ConversationScope, messageID, before, after int) (state.Window, error) {
	if err := ctx.Err(); err != nil {
		return state.Window{}, err
	}
	before = min(max(before, 0), state.MaxReadMessages)
	after = min(max(after, 0), state.MaxReadMessages)

	s.mu.RLock()
	defer s.mu.RUnlock()

	bucket, ok := s.streams[scopeKey(scope)]
	if !ok || messageID < 1 {
		result := state.Window{}
		if ok {
			result.Overview = bucket.overview()
		}

		return result, nil
	}

	ordered := make([]int, 0, len(bucket.messages))
	for i, msg := range bucket.messages {
		if msg.MessageID > 0 {
			ordered = append(ordered, i)
		}
	}
	slices.SortFunc(ordered, func(a, b int) int {
		return cmp.Compare(bucket.messages[a].MessageID, bucket.messages[b].MessageID)
	})
	position, found := slices.BinarySearchFunc(ordered, messageID, func(i, id int) int {
		return cmp.Compare(bucket.messages[i].MessageID, id)
	})

	result := state.Window{Overview: bucket.overview()}
	if !found {
		return result, nil
	}

	result.Found = true
	result.Target = cloneMessage(bucket.messages[ordered[position]])
	result.Before = make([]state.Message, 0, min(before, position))
	for i := position - 1; i >= 0 && len(result.Before) < before; i-- {
		result.Before = append(result.Before, cloneMessage(bucket.messages[ordered[i]]))
	}
	result.After = make([]state.Message, 0, min(after, len(ordered)-position-1))
	for i := position + 1; i < len(ordered) && len(result.After) < after; i++ {
		result.After = append(result.After, cloneMessage(bucket.messages[ordered[i]]))
	}
	result.StartReached = position-len(result.Before) == 0
	result.EndReached = position+len(result.After) == len(ordered)-1

	return result, nil
}

// ListReplies returns the retained direct replies to parentID, oldest first.
// See state.ConversationStore for the contract.
func (s *ConversationStore) ListReplies(ctx context.Context, scope state.ConversationScope, parentID int, excludeIDs []int, limit int) ([]state.Message, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	limit = boundedLimit(limit)
	if len(excludeIDs) > state.MaxReadMessages {
		excludeIDs = excludeIDs[:state.MaxReadMessages]
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]state.Message, 0)
	bucket, ok := s.streams[scopeKey(scope)]
	if !ok || parentID < 1 {
		return result, false, nil
	}

	for _, msg := range bucket.messages {
		if msg.ReplyTo == nil || msg.ReplyTo.MessageID != parentID {
			continue
		}
		if msg.MessageID != 0 && slices.Contains(excludeIDs, msg.MessageID) {
			continue
		}
		if len(result) >= limit {
			return result, true, nil
		}
		result = append(result, cloneMessage(msg))
	}

	return result, false, nil
}

// ScanBackward pages through the retained messages matching f, newest first.
// See state.ConversationStore and state.ScanPage for the contract.
func (s *ConversationStore) ScanBackward(ctx context.Context, scope state.ConversationScope, f state.ScanFilter, beforeSeq int64, limit int) (state.ScanPage, error) {
	if err := ctx.Err(); err != nil {
		return state.ScanPage{}, err
	}
	limit = boundedLimit(limit)

	s.mu.RLock()
	defer s.mu.RUnlock()

	result := state.ScanPage{Messages: make([]state.Message, 0)}
	bucket, ok := s.streams[scopeKey(scope)]
	if !ok {
		return result, nil
	}

	for i := len(bucket.messages) - 1; i >= 0; i-- {
		msg := bucket.messages[i]
		if beforeSeq > 0 && msg.Seq >= beforeSeq {
			continue
		}
		if !scanMatches(msg, f) {
			continue
		}
		if len(result.Messages) >= limit {
			// Another match remains: the next page starts below the last
			// message returned.
			result.NextBefore = result.Messages[len(result.Messages)-1].Seq

			return result, nil
		}
		result.Messages = append(result.Messages, cloneMessage(msg))
	}

	return result, nil
}

func scanMatches(msg state.Message, f state.ScanFilter) bool {
	if f.ExcludeOwn && msg.IsMe {
		return false
	}
	if f.HasImage && !msg.HasImage {
		return false
	}
	if f.HasURL && !mentionsHTTPURL(msg.Text) && (msg.ReplyTo == nil || !mentionsHTTPURL(msg.ReplyTo.Text)) {
		return false
	}

	return true
}

// mentionsHTTPURL reports whether text contains "http://" or "https://" in any
// letter case. It is deliberately loose: the caller decides what is a link.
func mentionsHTTPURL(text string) bool {
	lower := strings.ToLower(text)

	return strings.Contains(lower, "http://") || strings.Contains(lower, "https://")
}

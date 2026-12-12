package memory

import (
	"context"
	"slices"

	"telegram-ollama-reply-bot/internal/state"
)

// maxSearchURLsPerStream bounds the tool-returned URLs kept per conversation.
// One web search returns a handful, but a feed tool call can return up to
// thirty item links, so the bound covers several of those plus recent
// searches.
//
// REBASE(#231): the history daemon must keep this same per-stream bound of 256
// (this branch raised it for the feed tools), or the daemon would forget URLs
// the model was just shown. One remember call carries at most maxFeedItemLimit
// (30) item links from read_feed or maxFeedsFound (10) feeds from find_feeds,
// well inside the daemon's per-request limit (maxURLs = 64 in
// internal/historyd/validate.go, enforced by fitURLs, which keeps the newest
// 64). Keep maxFeedItemLimit and maxFeedsFound at or below that limit. Remove
// this note after the rebase.
const maxSearchURLsPerStream = 256

// RememberSearchURLs records URLs returned by web search and feed tools next
// to a conversation.
// See the ConversationStore interface for the contract.
func (s *ConversationStore) RememberSearchURLs(ctx context.Context, scope state.ConversationScope, urls []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	key := scopeKey(scope)
	bucket, ok := s.streams[key]
	if !ok {
		return nil
	}

	var added int64
	for _, url := range urls {
		if url == "" {
			continue
		}
		if i := slices.Index(bucket.searchURLs, url); i >= 0 {
			bucket.searchURLs = slices.Delete(bucket.searchURLs, i, i+1)
		} else {
			added += int64(len(url))
		}
		bucket.searchURLs = append(bucket.searchURLs, url)
	}
	if excess := len(bucket.searchURLs) - maxSearchURLsPerStream; excess > 0 {
		for _, dropped := range bucket.searchURLs[:excess] {
			added -= int64(len(dropped))
		}
		bucket.searchURLs = slices.Delete(bucket.searchURLs, 0, excess)
	}

	bucket.bytes += added
	s.totalBytes += added
	s.touchStreamOrder(key)
	s.evictIfNeeded()
	s.budget.Set("conversation", s.totalBytes)

	return nil
}

// SearchURLs returns the remembered tool-returned URLs, oldest first.
func (s *ConversationStore) SearchURLs(ctx context.Context, scope state.ConversationScope) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	bucket, ok := s.streams[scopeKey(scope)]
	if !ok {
		return nil, nil
	}

	return slices.Clone(bucket.searchURLs), nil
}
